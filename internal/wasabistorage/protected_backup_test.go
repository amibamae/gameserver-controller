package wasabistorage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

const (
	isolationBucket = "gsc-example-isolation"
	isolationARN    = "arn:aws:s3:::" + isolationBucket
	ingestKey       = "backups/ingest/instance-a/capture-a"
)

// This fixture evaluates only the identity-policy subset used by the examples.
// It is not an emulator for Wasabi IAM, bucket policies, or Object Lock.
type backupPolicy struct {
	Version   string
	Statement []backupPolicyRule
}

type backupPolicyRule struct {
	Effect                                   string
	Action, NotAction, Resource, NotResource []string
}

func loadBackupPolicy(t *testing.T, role string) backupPolicy {
	t.Helper()
	path := filepath.Join("..", "..", "configs", "wasabi-backup", role+".example.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var policy backupPolicy
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&policy); err != nil || policy.Version != "2012-10-17" {
		t.Fatalf("decode %s: %+v, %v", role, policy, err)
	}
	return policy
}

func (p backupPolicy) permits(action, resource string) bool {
	var allowed bool
	for _, rule := range p.Statement {
		if !rule.matches(action, resource) {
			continue
		}
		if rule.Effect == "Deny" {
			return false
		}
		allowed = allowed || rule.Effect == "Allow"
	}
	return allowed
}

func (r backupPolicyRule) matches(action, resource string) bool {
	return matchesBackupRule(r.Action, r.NotAction, action) &&
		matchesBackupRule(r.Resource, r.NotResource, resource)
}

func matchesBackupRule(allow, except []string, value string) bool {
	match := func(pattern string) bool {
		prefix, wildcard := strings.CutSuffix(pattern, "*")
		return pattern == value || (wildcard && strings.HasPrefix(value, prefix))
	}
	if len(except) != 0 {
		return !slices.ContainsFunc(except, match)
	}
	return slices.ContainsFunc(allow, match)
}

func TestBackupCredentialPolicyBoundaries(t *testing.T) {
	backend := loadBackupPolicy(t, "backend-ingest")
	recovery := loadBackupPolicy(t, "recovery")
	promotion := loadBackupPolicy(t, "promotion")
	// Include a coincidental broad grant to prove that the backend and
	// recovery restrictions are explicit denies, rather than just missing allows.
	broad := backupPolicyRule{Effect: "Allow", Action: []string{"*"}, Resource: []string{"*"}}
	backend.Statement = append(backend.Statement, broad)
	recovery.Statement = append(recovery.Statement, broad)
	protected := isolationARN + "/backups/protected/instance-a/prior"
	own := isolationARN + "/" + ingestKey
	for _, test := range []struct {
		role             backupPolicy
		action, resource string
		want             bool
	}{
		{backend, "s3:PutObject", own, true},
		{backend, "s3:PutObject", isolationARN + "/backups/ingest/instance-a-other/capture", false},
		{backend, "s3:PutObject", protected, false},
		{backend, "s3:DeleteObject", own, false},
		{backend, "s3:DeleteObjectVersion", protected, false},
		{backend, "s3:PutObjectRetention", protected, false},
		{backend, "s3:PutObjectLegalHold", protected, false},
		{backend, "s3:BypassGovernanceRetention", protected, false},
		{backend, "s3:PutLifecycleConfiguration", isolationARN, false},
		{backend, "s3:PutBucketVersioning", isolationARN, false},
		{backend, "s3:GetObjectVersion", protected, false},
		{backend, "s3:PutBucketPolicy", isolationARN, false},
		{promotion, "s3:GetObjectVersion", own, true},
		{promotion, "s3:PutObject", protected, true},
		{promotion, "s3:DeleteObjectVersion", protected, false},
		{promotion, "s3:PutObjectRetention", protected, false},
		{recovery, "s3:GetObjectVersion", protected, true},
		{recovery, "s3:GetObject", protected, false},
		{recovery, "s3:GetObjectVersion", own, false},
		{recovery, "s3:PutObject", protected, false},
	} {
		if got := test.role.permits(test.action, test.resource); got != test.want {
			t.Errorf("policy for %s on %s = %v, want %v", test.action, test.resource, got, test.want)
		}
	}
}

type isolatedBackupState struct {
	loseCopyReply bool
	versioning    types.BucketVersioningStatus
	versions      map[[2]string][]byte
	current       map[string]string
	copies        int
	corruptCopy   bool
}

type isolatedBackupS3 struct {
	*memoryS3 // Provides the unused SDK methods. Protected backup uses only the methods below.
	state     *isolatedBackupState
	policy    backupPolicy
}

func (s *isolatedBackupS3) PutObject(_ context.Context, input *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	key := aws.ToString(input.Key)
	if !s.permits("s3:PutObject", input.Bucket, key) {
		return nil, codedError("AccessDenied")
	}
	raw, err := io.ReadAll(input.Body)
	if err != nil {
		return nil, err
	}
	version := "upload-first"
	if s.state.current[key] != "" {
		version = "upload-new"
	}
	s.state.add(key, version, raw)
	return &s3.PutObjectOutput{VersionId: aws.String(version)}, nil
}

func (s *isolatedBackupState) add(key, version string, data []byte) {
	s.current[key] = version
	s.versions[[2]string{key, version}] = data
}

func (s *isolatedBackupS3) permits(action string, bucket *string, key string) bool {
	resource := "arn:aws:s3:::" + aws.ToString(bucket)
	if key != "" {
		resource += "/" + key
	}
	return s.policy.permits(action, resource)
}

func (s *isolatedBackupS3) GetBucketVersioning(_ context.Context, input *s3.GetBucketVersioningInput, _ ...func(*s3.Options)) (*s3.GetBucketVersioningOutput, error) {
	if !s.permits("s3:GetBucketVersioning", input.Bucket, "") {
		return nil, codedError("AccessDenied")
	}
	return &s3.GetBucketVersioningOutput{Status: s.state.versioning}, nil
}

func (s *isolatedBackupS3) HeadObject(_ context.Context, input *s3.HeadObjectInput, _ ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	key := aws.ToString(input.Key)
	if !s.permits("s3:GetObject", input.Bucket, key) {
		return nil, codedError("AccessDenied")
	}
	if s.state.current[key] == "" {
		return nil, codedError("NotFound")
	}
	return &s3.HeadObjectOutput{VersionId: aws.String(s.state.current[key])}, nil
}

func (s *isolatedBackupS3) GetObject(_ context.Context, input *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	key, version := aws.ToString(input.Key), aws.ToString(input.VersionId)
	if !s.permits("s3:GetObjectVersion", input.Bucket, key) || version == "" {
		return nil, codedError("AccessDenied")
	}
	raw, ok := s.state.versions[[2]string{key, version}]
	if !ok {
		return nil, codedError("NoSuchVersion")
	}
	return &s3.GetObjectOutput{Body: io.NopCloser(bytes.NewReader(raw)), VersionId: aws.String(version)}, nil
}

func (s *isolatedBackupS3) CopyObject(_ context.Context, input *s3.CopyObjectInput, configure ...func(*s3.Options)) (*s3.CopyObjectOutput, error) {
	var options s3.Options
	for _, apply := range configure {
		apply(&options)
	}
	if options.Retryer == nil || options.Retryer.MaxAttempts() != 1 {
		return nil, errors.New("copy must disable automatic retries")
	}
	source, err := url.Parse("/" + aws.ToString(input.CopySource))
	if err != nil {
		return nil, err
	}
	bucket, key, _ := strings.Cut(strings.TrimPrefix(source.Path, "/"), "/")
	target := aws.ToString(input.Key)
	if !s.permits("s3:GetObjectVersion", &bucket, key) || !s.permits("s3:PutObject", input.Bucket, target) {
		return nil, codedError("AccessDenied")
	}
	data, ok := s.state.versions[[2]string{key, source.Query().Get("versionId")}]
	if !ok {
		return nil, codedError("NoSuchVersion")
	}
	if s.state.corruptCopy {
		data = slices.Clone(data)
		data[0] ^= 0xff
	}
	const version = "protected-original"
	s.state.add(target, version, data)
	s.state.copies++
	if s.state.loseCopyReply {
		return nil, errors.New("lost copy reply")
	}
	return &s3.CopyObjectOutput{VersionId: aws.String(version)}, nil
}

func isolatedBackupAdapter(t *testing.T, state *isolatedBackupState, role string) *Adapter {
	t.Helper()
	profile := testConfig()
	profile.Container = isolationBucket
	profile.KeyPrefix = "backups/"
	profile.RequireVersionIDs = true
	client := &isolatedBackupS3{state: state, policy: loadBackupPolicy(t, role)}
	impl, err := newAdapter(profile, testProtocolVersion, testCredentials{}, func(_, _, _, _ string) s3Client { return client })
	if err != nil {
		t.Fatal(err)
	}
	return impl
}

func isolatedUpload(t *testing.T, state *isolatedBackupState, data string) BackupUpload {
	t.Helper()
	client := &isolatedBackupS3{state: state, policy: loadBackupPolicy(t, "backend-ingest")}
	put, err := client.PutObject(t.Context(), &s3.PutObjectInput{
		Bucket: aws.String(isolationBucket), Key: aws.String(ingestKey), Body: strings.NewReader(data),
	})
	if err != nil {
		t.Fatal(err)
	}
	return BackupUpload{InstanceID: "instance-a", CaptureID: "capture-a",
		VersionID: aws.ToString(put.VersionId), SizeBytes: int64(len(data)), SHA256: checksumOf(data).Digest}
}

func TestProtectedBackupRejectsBadPromotionAndRestoresExactVersion(t *testing.T) {
	state := &isolatedBackupState{versioning: types.BucketVersioningStatusEnabled, versions: make(map[[2]string][]byte), current: make(map[string]string)}
	const original = "known-good archive"
	first := isolatedUpload(t, state, original)
	second := isolatedUpload(t, state, "new unapproved data")
	promotion := isolatedBackupAdapter(t, state, "promotion")
	prior, err := promotion.PromoteBackup(t.Context(), first, acceptTestBackupIntent)
	if err != nil {
		t.Fatal(err)
	}
	checkFailedBackupPromotion(t, state, promotion, second)
	assertIndependentBackupRestore(t, state, prior, original)
}

func checkFailedBackupPromotion(t *testing.T, state *isolatedBackupState, promotion *Adapter, upload BackupUpload) {
	t.Helper()
	badDigest := upload
	badDigest.SHA256 = checksumOf("wrong data").Digest
	bad, err := promotion.PromoteBackup(t.Context(), badDigest, acceptTestBackupIntent)
	if err == nil || err.Error() != "Wasabi object checksum does not match the backup manifest" {
		t.Fatalf("unverified ingest returned %v", err)
	}
	if state.copies != 1 || bad != (ProtectedBackupReceipt{}) {
		t.Fatalf("bad ingest was promoted: %+v, copies %d", bad, state.copies)
	}
	state.corruptCopy = true
	bad, err = promotion.PromoteBackup(t.Context(), upload, acceptTestBackupIntent)
	if err == nil || err.Error() != "protected copy could not be verified at its exact version" || bad != (ProtectedBackupReceipt{}) {
		t.Fatalf("corrupt copy returned %+v, %v", bad, err)
	}
}

func assertIndependentBackupRestore(t *testing.T, state *isolatedBackupState, receipt ProtectedBackupReceipt, want string) {
	t.Helper()
	delete(state.versions, [2]string{ingestKey, "upload-first"})
	delete(state.versions, [2]string{ingestKey, "upload-new"})
	protected := "backups/protected/instance-a/" + receipt.ObjectID
	state.add(protected, "unrelated-current-version", []byte("different version"))
	client := &isolatedBackupS3{state: state, policy: loadBackupPolicy(t, "backend-ingest")}
	if _, err := client.PutObject(t.Context(), &s3.PutObjectInput{
		Bucket: aws.String(isolationBucket), Key: aws.String(protected), Body: strings.NewReader("overwrite"),
	}); err == nil || err.Error() != "AccessDenied" {
		t.Fatalf("backend overwrite was not refused: %v", err)
	}
	recovery := isolatedBackupAdapter(t, state, "recovery")
	var archive bytes.Buffer
	if err := recovery.RestoreProtectedBackup(t.Context(), receipt, &archive); err != nil || archive.String() != want {
		t.Fatalf("independent restore = %q, %v, want %q", &archive, err, want)
	}
}

func TestProtectedBackupRequiresVersionedStorageAndExactUpload(t *testing.T) {
	state := &isolatedBackupState{versioning: types.BucketVersioningStatusSuspended}
	promotion := isolatedBackupAdapter(t, state, "promotion")
	upload := BackupUpload{
		InstanceID: "instance-a", CaptureID: "capture-a", VersionID: "upload-first",
		SizeBytes: 1, SHA256: checksumOf("a").Digest,
	}
	if _, err := promotion.PromoteBackup(t.Context(), upload, acceptTestBackupIntent); err == nil ||
		err.Error() != "backup promotion requires enabled Wasabi bucket versioning" {
		t.Fatalf("suspended versioning refusal = %v", err)
	}
	state.versioning = types.BucketVersioningStatusEnabled
	upload.VersionID = "null"
	if _, err := promotion.PromoteBackup(t.Context(), upload, acceptTestBackupIntent); err == nil ||
		err.Error() != "backup promotion requires an exact ingest version, size, and SHA-256 within the configured copy limit" {
		t.Fatalf("null version refusal = %v", err)
	}
	if state.copies != 0 {
		t.Fatalf("unsafe promotion sent %d copies", state.copies)
	}
}

func acceptTestBackupIntent(ProtectedBackupIntent) error { return nil }

func TestProtectedBackupReconcilesLostReplyWithoutCopyingAgain(t *testing.T) {
	state := &isolatedBackupState{
		versioning: types.BucketVersioningStatusEnabled, loseCopyReply: true,
		versions: make(map[[2]string][]byte), current: make(map[string]string),
	}
	upload := isolatedUpload(t, state, "good archive")
	promotion := isolatedBackupAdapter(t, state, "promotion")
	errDisk := errors.New("intent could not be persisted")
	if _, err := promotion.PromoteBackup(t.Context(), upload, func(ProtectedBackupIntent) error { return errDisk }); !errors.Is(err, errDisk) || state.copies != 0 {
		t.Fatalf("copy dispatched without durable intent: %v, copies %d", err, state.copies)
	}
	intent := recordLostBackupCopy(t, state, promotion, upload)
	reopened := isolatedBackupAdapter(t, state, "promotion")
	receipt, err := reopened.ReconcileProtectedBackup(t.Context(), intent)
	if err != nil || receipt.ObjectID != intent.ObjectID || receipt.VersionID != "protected-original" {
		t.Fatalf("reconciled receipt = %+v, %v", receipt, err)
	}
	if state.copies != 1 {
		t.Fatalf("reconciliation repeated copy: %d copies", state.copies)
	}
}

func recordLostBackupCopy(t *testing.T, state *isolatedBackupState, promotion *Adapter, upload BackupUpload) ProtectedBackupIntent {
	t.Helper()
	var intent ProtectedBackupIntent
	receipt, err := promotion.PromoteBackup(t.Context(), upload, func(value ProtectedBackupIntent) error {
		if state.copies != 0 {
			t.Fatal("copy happened before intent persistence")
		}
		intent = value
		return nil
	})
	if err == nil || err.Error() != "protected Wasabi copy failed" || receipt != (ProtectedBackupReceipt{}) {
		t.Fatalf("ambiguous provider reply = %+v, %v", receipt, err)
	}
	return intent
}
