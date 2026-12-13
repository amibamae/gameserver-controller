package wasabistorage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"regexp"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// BackupUpload identifies one immutable ingest version and its independently
// approved byte count and digest. The operator supplies it to promotion.
type BackupUpload struct {
	InstanceID string `json:"instance_id"`
	CaptureID  string `json:"capture_id"`
	VersionID  string `json:"version_id"`
	SizeBytes  int64  `json:"size_bytes"`
	SHA256     string `json:"sha256"`
}

// ProtectedBackupIntent is persisted by the supervising controller before
// dispatch. The destination is unique to this exact upload and never reused.
type ProtectedBackupIntent struct {
	Bucket   string       `json:"bucket"`
	ObjectID string       `json:"object_id"`
	Upload   BackupUpload `json:"upload"`
}

// ProtectedBackupReceipt identifies an exact protected version for recovery
// after the source instance is gone. Keep it outside the backend.
type ProtectedBackupReceipt struct {
	Bucket     string `json:"bucket"`
	InstanceID string `json:"instance_id"`
	ObjectID   string `json:"object_id"`
	VersionID  string `json:"version_id"`
	SizeBytes  int64  `json:"size_bytes"`
	SHA256     string `json:"sha256"`
}

var (
	backupSegmentPattern = regexp.MustCompile("^[a-z0-9][a-z0-9-]{0,63}$")
	protectedIDPattern   = regexp.MustCompile("^[0-9a-f]{32}$")
)

// PromoteBackup verifies the submitted version before copying it to a fresh
// protected key. It issues a receipt only after verifying the exact copy.
func (a *Adapter) PromoteBackup(ctx context.Context, upload BackupUpload, persist func(ProtectedBackupIntent) error) (ProtectedBackupReceipt, error) {
	if persist == nil || !a.validBackupUpload(upload) {
		return ProtectedBackupReceipt{}, errors.New("backup promotion requires an exact ingest version, size, and SHA-256 within the configured copy limit")
	}
	client, err := a.protectedBackupClient(ctx)
	if err != nil {
		return ProtectedBackupReceipt{}, err
	}
	if a.versioningState(ctx, client) != "enabled" {
		return ProtectedBackupReceipt{}, errors.New("backup promotion requires enabled Wasabi bucket versioning")
	}
	source := a.backupObject("ingest", upload.InstanceID, upload.CaptureID, upload.VersionID)
	expected := backupReadInput(source, upload.SizeBytes, upload.SHA256)
	if err := readProtectedBackup(ctx, client, expected, io.Discard); err != nil {
		return ProtectedBackupReceipt{}, err
	}
	return a.copyProtectedBackup(ctx, client, upload, expected, persist)
}

func (a *Adapter) validBackupUpload(upload BackupUpload) bool {
	return backupSegmentPattern.MatchString(upload.InstanceID) && backupSegmentPattern.MatchString(upload.CaptureID) &&
		a.validProtectedBackupBytes(upload.SizeBytes, upload.SHA256) && validBackupVersion(upload.VersionID)
}

func (a *Adapter) validProtectedBackupBytes(size int64, digest string) bool {
	return size > 0 && size <= maxServerSideCopySize && validExpected(size, backupChecksum(digest), a.config.MaxObjectBytes)
}

func validBackupVersion(version string) bool {
	return immutableVersion(version) && len(version) <= 1024 && strings.TrimSpace(version) == version && !strings.ContainsAny(version, "\r\n\x00")
}

func (a *Adapter) copyProtectedBackup(ctx context.Context, client s3Client, upload BackupUpload, expected GetInput, persist func(ProtectedBackupIntent) error) (ProtectedBackupReceipt, error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return ProtectedBackupReceipt{}, errors.New("could not allocate a protected backup key")
	}
	id := hex.EncodeToString(nonce[:])
	destination := a.backupObject("protected", upload.InstanceID, id, "").objectTarget
	if err := a.checkCopyDestination(ctx, client, destination); err != nil {
		return ProtectedBackupReceipt{}, err
	}
	intent := ProtectedBackupIntent{Bucket: a.config.Container, ObjectID: id, Upload: upload}
	if err := persist(intent); err != nil {
		return ProtectedBackupReceipt{}, err
	}
	ref, err := a.writeProtectedCopy(ctx, client, expected, destination)
	if err != nil {
		return ProtectedBackupReceipt{}, err
	}
	return verifyProtectedCopy(ctx, client, intent, ref)
}

// ReconcileProtectedBackup checks a previously reserved destination. It can
// issue a receipt for the exact verified version but cannot repeat the copy.
func (a *Adapter) ReconcileProtectedBackup(ctx context.Context, intent ProtectedBackupIntent) (ProtectedBackupReceipt, error) {
	if intent.Bucket != a.config.Container || !protectedIDPattern.MatchString(intent.ObjectID) || !a.validBackupUpload(intent.Upload) {
		return ProtectedBackupReceipt{}, errors.New("invalid protected backup intent")
	}
	client, err := a.protectedBackupClient(ctx)
	if err != nil {
		return ProtectedBackupReceipt{}, err
	}
	ref := a.backupObject("protected", intent.Upload.InstanceID, intent.ObjectID, "")
	head, err := client.HeadObject(ctx, a.headRequest(ref.Key, ""))
	if err != nil || head == nil || !validBackupVersion(observedVersion(head.VersionId)) {
		return ProtectedBackupReceipt{}, errors.New("protected copy remains unresolved; inspect the reserved destination before retrying")
	}
	ref.VersionID = observedVersion(head.VersionId)
	return verifyProtectedCopy(ctx, client, intent, ref)
}

func verifyProtectedCopy(ctx context.Context, client s3Client, intent ProtectedBackupIntent, ref objectReference) (ProtectedBackupReceipt, error) {
	upload := intent.Upload
	if err := readProtectedBackup(ctx, client, backupReadInput(ref, upload.SizeBytes, upload.SHA256), io.Discard); err != nil {
		return ProtectedBackupReceipt{}, sideEffectError("protected copy could not be verified at its exact version")
	}
	return ProtectedBackupReceipt{
		Bucket: intent.Bucket, InstanceID: upload.InstanceID, ObjectID: intent.ObjectID,
		VersionID: ref.VersionID, SizeBytes: upload.SizeBytes, SHA256: strings.ToLower(upload.SHA256),
	}, nil
}

func (a *Adapter) writeProtectedCopy(ctx context.Context, client s3Client, expected GetInput, target objectTarget) (objectReference, error) {
	input := a.copyRequest(CopyInput{
		SourceRef: expected.ObjectRef, Destination: target,
		ExpectedSizeBytes: expected.ExpectedSizeBytes, ExpectedChecksum: expected.ExpectedChecksum,
	})
	// Keep only the verified bytes. Ingest controls its own metadata and tags.
	input.MetadataDirective = types.MetadataDirectiveReplace
	input.TaggingDirective = types.TaggingDirectiveReplace
	result, err := client.CopyObject(ctx, input, func(options *s3.Options) {
		options.Retryer = aws.NopRetryer{}
	})
	if err != nil {
		return objectReference{}, sideEffectError("protected Wasabi copy failed")
	}
	ref, err := a.copiedReference(target, result)
	if err != nil {
		return objectReference{}, err
	}
	if !validBackupVersion(ref.VersionID) {
		return objectReference{}, sideEffectError("protected copy did not return an exact version")
	}
	return ref, nil
}

// RestoreProtectedBackup streams and verifies the version named by a trusted
// receipt using the caller's independent read-only Wasabi credentials. The
// caller must keep sink private until this method returns successfully.
func (a *Adapter) RestoreProtectedBackup(ctx context.Context, receipt ProtectedBackupReceipt, sink io.Writer) error {
	if sink == nil || !a.validBackupReceipt(receipt) {
		return errors.New("backup recovery requires a valid exact protected receipt and destination")
	}
	client, err := a.protectedBackupClient(ctx)
	if err != nil {
		return err
	}
	ref := a.backupObject("protected", receipt.InstanceID, receipt.ObjectID, receipt.VersionID)
	return readProtectedBackup(ctx, client, backupReadInput(ref, receipt.SizeBytes, receipt.SHA256), sink)
}

func (a *Adapter) validBackupReceipt(receipt ProtectedBackupReceipt) bool {
	identityMatches := receipt.Bucket == a.config.Container && backupSegmentPattern.MatchString(receipt.InstanceID) &&
		protectedIDPattern.MatchString(receipt.ObjectID)
	return identityMatches && a.validProtectedBackupBytes(receipt.SizeBytes, receipt.SHA256) && validBackupVersion(receipt.VersionID)
}

func (a *Adapter) protectedBackupClient(ctx context.Context) (s3Client, error) {
	if ctx == nil || ctx.Err() != nil || !a.config.RequireVersionIDs {
		return nil, errors.New("protected backup requires a live context and an exact-version Wasabi profile")
	}
	client, err := a.resolveClient()
	if err != nil || client == nil {
		return nil, errors.New("Wasabi credentials are unavailable")
	}
	return client, nil
}

func (a *Adapter) backupObject(area, instance, id, version string) objectReference {
	return objectReference{
		objectTarget: objectTarget{AdapterID: a.config.AdapterID, StorageProfile: a.config.StorageProfileID,
			EnvironmentID: a.config.EnvironmentID, Container: a.config.Container,
			Key: a.config.KeyPrefix + area + "/" + instance + "/" + id},
		VersionID: version,
	}
}

func backupReadInput(ref objectReference, size int64, digest string) GetInput {
	return GetInput{ObjectRef: ref, ExpectedSizeBytes: size, ExpectedChecksum: backupChecksum(digest)}
}

func backupChecksum(digest string) Checksum {
	return Checksum{Algorithm: "sha256", Digest: digest}
}

func readProtectedBackup(ctx context.Context, client s3Client, expected GetInput, sink io.Writer) error {
	observed, err := downloadVerified(ctx, client, expected, sink)
	if err != nil {
		return err
	}
	_, err = confirmedVersion(expected.ObjectRef.VersionID, observed.version)
	return err
}
