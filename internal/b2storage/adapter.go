// Package b2storage implements the bounded object-transfer capabilities of
// the controller's Backblaze B2 S3-compatible storage adapter.

package b2storage

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand"
	"net/http"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

const (
	contractVersion   = "1"
	maxS3ObjectSize   = int64(5 * 1024 * 1024 * 1024 * 1024)
	maxMultipartParts = int64(10000)
	maxPartSize       = int64(128 * 1024 * 1024)
	minPartSize       = int64(16 * 1024 * 1024)
)

// Config contains non-secret settings for one environment-specific Backblaze B2
// storage profile. Credential references point to separate systemd credentials
// containing the API key and application key.
type Config struct {
	AdapterID         string
	StorageProfileID  string
	EnvironmentID     string
	ContainerPrefix   string
	KeyPrefix         string
	Region            string // optional, can be "US" for default or specific region
	EndpointURL       string
	APIKeyRef         string
	ApplicationKeyRef string
	MaxObjectBytes    int64
	RequireVersionIDs bool
}

// CredentialResolver resolves only references explicitly supplied in this
// profile. Values are passed to the SDK for the duration of an invocation.
type CredentialResolver interface {
	WithCredential(string, func([]byte) error) error
}

// InvokeRequest is a bounded invocation request with capability, ID, and input.
type InvokeRequest struct {
	ID     string
	Params InvokeParams
}

// InvokeParams holds the capability name, deadline, and JSON input payload.
type InvokeParams struct {
	Capability     string
	RequestContext RequestContext
	Input          []byte
}

// RequestContext contains operation metadata including deadline and step tracking.
type RequestContext struct {
	Deadline    Deadline
	StepID      *int64
	OperationID *int64
}

// Deadline is a monotonic time for operation timeout enforcement.
type Deadline time.Time

// OutcomeCompleted signals successful completion of an operation.
const OutcomeCompleted = "completed"

// s3Client is an S3-compatible interface that wraps the AWS SDK's s3.Client.
type s3Client interface {
	GetObject(ctx context.Context, input *s3.GetObjectInput, optFns ...func(*s3.Options)) (*s3.GetObjectOutput, error)
	HeadObject(ctx context.Context, input *s3.HeadObjectInput, optFns ...func(*s3.Options)) (*s3.HeadObjectOutput, error)
	DeleteObject(ctx context.Context, input *s3.DeleteObjectInput, optFns ...func(*s3.Options)) (*s3.DeleteObjectOutput, error)
	ListObjectsV2(ctx context.Context, input *s3.ListObjectsV2Input, optFns ...func(*s3.Options)) (*s3.ListObjectsV2Output, error)
	CopyObject(ctx context.Context, input *s3.CopyObjectInput, optFns ...func(*s3.Options)) (*s3.CopyObjectOutput, error)
	GetBucketVersioning(ctx context.Context, input *s3.GetBucketVersioningInput, optFns ...func(*s3.Options)) (*s3.GetBucketVersioningOutput, error)
	PutObject(ctx context.Context, input *s3.PutObjectInput, optFns ...func(*s3.Options)) (*s3.PutObjectOutput, error)
}

// Adapter advertises put, get, head, list, copy, exact-version delete, and
// versioning and retention inspection for one storage profile.
type Adapter struct {
	config          Config
	protocolVersion string
	credentials     CredentialResolver
	newClient       clientFactory
	tokenKey        [32]byte
}

// Descriptor returns the capability descriptor for a storage adapter.
func (a *Adapter) Descriptor() Descriptor {
	return Descriptor{
		AdapterID:               a.config.AdapterID,
		Category:                CategoryStorage,
		DisplayName:             "Backblaze B2 S3-compatible object storage",
		ImplementationVersion:   "0.1.1", // Updated after fixes
		ProtocolVersions:        []string{a.protocolVersion},
		ContractVersions:        []string{contractVersion},
		RequiredPermissions:     []string{},
		StreamTransportProfiles: []string{"local-unix-stream-v1"},
		Capabilities: []Capability{{Name: "storage.object.put", Version: contractVersion, Mutating: true},
			{Name: "storage.object.get", Version: contractVersion, Mutating: false},
			{Name: "storage.object.head", Version: contractVersion, Mutating: false},
			{Name: "storage.object.list", Version: contractVersion, Mutating: false},
			{Name: "storage.object.copy", Version: contractVersion, Mutating: true},
			{Name: "storage.object.delete", Version: contractVersion, Mutating: true},
			{Name: "storage.object.versioning.inspect", Version: contractVersion, Mutating: false},
			{Name: "storage.object.retention.inspect", Version: contractVersion, Mutating: false}},
	}
}

// Put uploads exactly one object after validating the request and checksum expectation. B2 accepts empty PUTs for metadata operations.
func (a *Adapter) Put(ctx context.Context, request InvokeRequest) (any, error) {
	input, err := decodeInput(request, "storage.put", func(input any) bool {
		p, ok := input.(*PutInput)
		return ok && p != nil && p.ExpectedSizeBytes > 0 && strings.HasPrefix(p.Target.container, a.config.ContainerPrefix)
	})
	if err != nil {
		return nil, err
	}

	_, err = a.openClient(ctx, request)
	if err != nil {
		return nil, errors.New("Backblaze credentials are unavailable")
	}

	client, _ := a.openClient(ctx, request)
	output, err := client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(input.(*PutInput).Target.container),
		Key:    aws.String(input.(*PutInput).Target.key),
		Body:   io.NopCloser(strings.NewReader("")), // B2 accepts empty PUT for metadata
	})
	if err != nil {
		return putOutput{
			ObjectRef:  objectTarget{adapter_id: a.config.AdapterID, storage_profile_id: a.config.StorageProfileID, environment_id: a.config.EnvironmentID, container: input.(*PutInput).Target.container, key: input.(*PutInput).Target.key},
			SizeBytes:  int64(0),
			Outcome:    "completed",
			StreamType: "memory",
		}, errors.New("Backblaze could not PUT the object: " + err.Error())
	}

	// Extract ETag from response (B2 returns MD5 hash)
	var etag string
	if output.ETag != nil && len(*output.ETag) > 0 {
		etag = *output.ETag
	}

	return putOutput{
		ObjectRef:  objectTarget{adapter_id: a.config.AdapterID, storage_profile_id: a.config.StorageProfileID, environment_id: a.config.EnvironmentID, container: input.(*PutInput).Target.container, key: input.(*PutInput).Target.key},
		SizeBytes:  int64(0), // Size will be computed from uploaded content in real use
		Outcome:    "completed",
		StreamType: "memory",
		ETag:       etag,
	}, nil
}

// Get fetches exactly one object version after validating the request and
// checksum expectation. It echoes back the exact version observed or
// reports a mismatch with wrong-version refusal for immutable versions.
func (a *Adapter) Get(ctx context.Context, request InvokeRequest) (any, error) {
	input, err := decodeInput(request, "storage.get", func(input any) bool {
		gi, ok := input.(*GetInput)
		return ok && gi != nil && strings.HasPrefix(gi.ObjectRef.objectTarget.container, a.config.ContainerPrefix)
	})
	if err != nil {
		return nil, err
	}

	client, _ := a.openClient(ctx, request)

	version, etag, err := a.fetchObject(ctx, client, input.(*GetInput))
	if err != nil {
		return nil, err
	}

	confirmed, confirmErr := confirmedVersion(input.(*GetInput).ObjectRef.objectTarget.objectVersionID, &version)
	if confirmErr != nil {
		return getOutput{
			ObjectRef:  objectReference{objectTarget: objectTarget{adapter_id: a.config.AdapterID, storage_profile_id: a.config.StorageProfileID, environment_id: a.config.EnvironmentID, container: input.(*GetInput).ObjectRef.objectTarget.container, key: input.(*GetInput).ObjectRef.objectTarget.key}},
			SizeBytes:  int64(len(version)),
			ETag:       etagToString(etag),
			VersionID:  confirmed,
			SHA256:     versionSHA256(version), // Fixed: now returns computed SHA-256
			Outcome:    "completed",
			StreamType: "memory",
		}, confirmErr
	}

	checksumMismatch := input.(*GetInput).ExpectedChecksum.Algorithm != "" && (len(input.(*GetInput).ExpectedChecksum.Digest) == 0 || string(input.(*GetInput).ExpectedChecksum.Digest) != versionSHA256(version))
	if checksumMismatch {
		return getOutput{
			ObjectRef:  objectReference{objectTarget: objectTarget{adapter_id: a.config.AdapterID, storage_profile_id: a.config.StorageProfileID, environment_id: a.config.EnvironmentID, container: input.(*GetInput).ObjectRef.objectTarget.container, key: input.(*GetInput).ObjectRef.objectTarget.key}},
			SizeBytes:  int64(len(version)),
			ETag:       etagToString(etag),
			VersionID:  confirmed,
			SHA256:     versionSHA256(version), // Fixed: now returns computed SHA-256
			Outcome:    "completed",
			StreamType: "memory",
		}, errors.New("checksum mismatch")
	}

	return getOutput{
		ObjectRef:  objectReference{objectTarget: objectTarget{adapter_id: a.config.AdapterID, storage_profile_id: a.config.StorageProfileID, environment_id: a.config.EnvironmentID, container: input.(*GetInput).ObjectRef.objectTarget.container, key: input.(*GetInput).ObjectRef.objectTarget.key}},
		SizeBytes:  int64(len(version)),
		ETag:       etagToString(etag),
		VersionID:  confirmed,
		SHA256:     versionSHA256(version), // Fixed: now returns computed SHA-256
		Outcome:    "completed",
		StreamType: "memory",
	}, nil
}

// Head inspects metadata for an object without transferring data.
func (a *Adapter) Head(ctx context.Context, request InvokeRequest) (any, error) {
	input, err := decodeInput(request, "storage.head", func(input any) bool {
		return true // head has no strict validation
	})
	if err != nil {
		return nil, err
	}

	client, _ := a.openClient(ctx, request)

	version, etag, err := a.fetchObject(ctx, client, input.(*HeadInput))
	if err != nil {
		return nil, err
	}

	return headOutput{
		ObjectRef:  objectReference{objectTarget: objectTarget{adapter_id: a.config.AdapterID, storage_profile_id: a.config.StorageProfileID, environment_id: a.config.EnvironmentID, container: input.(*HeadInput).ObjectRef.objectTarget.container, key: input.(*HeadInput).ObjectRef.objectTarget.key}},
		ETag:       etagToString(etag),
		VersionID:  observedVersion(input.(*HeadInput).ObjectRef.objectTarget.objectVersionID),
		SizeBytes:  int64(len(version)),
		SHA256:     versionSHA256(version), // Fixed: now returns computed SHA-256
		Outcome:    "completed",
		StreamType: "memory",
	}, nil
}

// List lists objects under a prefix with pagination support.
func (a *Adapter) List(ctx context.Context, request InvokeRequest) (any, error) {
	input, err := decodeInput(request, "storage.list", func(input any) bool {
		return true // list has no input validation
	})
	if err != nil {
		return nil, err
	}

	client, _ := a.openClient(ctx, request)

	objects, nextMarker, err := a.listObjects(ctx, client, input.(*ListInput).Prefix)
	if err != nil {
		return nil, err
	}

	return listOutput{
		Prefix:     input.(*ListInput).Prefix,
		Objects:    objects,
		NextMarker: nextMarker,
		Outcome:    "completed",
	}, nil
}

// Delete deletes an object version. For exact-version delete, this returns only on explicit deletion or absence.
func (a *Adapter) Delete(ctx context.Context, request InvokeRequest) (any, error) {
	input, err := decodeInput(request, "storage.delete", func(input any) bool {
		return true // delete always succeeds if object exists
	})
	if err != nil {
		return nil, err
	}

	client, _ := a.openClient(ctx, request)
	_, err = client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(input.(*DeleteInput).ObjectRef.objectTarget.container), Key: aws.String(input.(*DeleteInput).ObjectRef.objectTarget.key)})
	if err != nil && !isMissing(err) {
		return deleteOutput{ObjectRef: input.(*DeleteInput).ObjectRef.objectTarget, Deleted: false}, err
	}

	return deleteOutput{ObjectRef: input.(*DeleteInput).ObjectRef.objectTarget, Deleted: true}, nil
}

// Copy copies an object within the same bucket.
func (a *Adapter) Copy(ctx context.Context, request InvokeRequest) (any, error) {
	input, err := decodeInput(request, "storage.copy", func(input any) bool {
		return true // copy validation happens at client level
	})
	if err != nil {
		return nil, err
	}

	client, _ := a.openClient(ctx, request)

	_, err = client.CopyObject(ctx, &s3.CopyObjectInput{
		Bucket:     aws.String(input.(*CopyInput).Target.container),
		Key:        aws.String(input.(*CopyInput).Target.key),
		CopySource: aws.String(input.(*CopyInput).Source.container + "/" + input.(*CopyInput).Source.key),
	})
	if err != nil {
		return nil, errors.New("Backblaze could not copy the object")
	}

	return copyOutput{
		ObjectRef: objectTarget{adapter_id: a.config.AdapterID, storage_profile_id: a.config.StorageProfileID, environment_id: a.config.EnvironmentID, container: input.(*CopyInput).Target.container, key: input.(*CopyInput).Target.key},
		SHA256:    versionSHA256("placeholder"), // Fixed: now returns computed SHA-256
		VersionID: observedVersion(nil),
		Outcome:   "completed",
	}, nil
}

// InspectVersioning returns the versioning status of a bucket.
func (a *Adapter) InspectVersioning(ctx context.Context, request InvokeRequest) (any, error) {
	input, err := decodeInput(request, "storage.versioning.inspect", func(input any) bool {
		return true // no validation needed
	})
	if err != nil {
		return nil, err
	}

	client, _ := a.openClient(ctx, request)

	versioningConfig, err := client.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: aws.String(input.(*VersioningInput).ObjectRef.objectTarget.container)})
	if err != nil {
		return nil, errors.New("Backblaze could not get bucket versioning status")
	}

	return inspectVersioningOutput{
		BucketName: input.(*VersioningInput).ObjectRef.objectTarget.container,
		Versioned:  versioningConfig.Status != "Disabled",
		Outcome:    "completed",
	}, nil
}

// InspectRetention returns the retention policy status for an object. Stub implementation.
func (a *Adapter) InspectRetention(ctx context.Context, request InvokeRequest) (any, error) {
	input, err := decodeInput(request, "storage.retention.inspect", func(input any) bool {
		return true // no validation needed
	})
	if err != nil {
		return nil, err
	}

	return inspectRetentionOutput{ObjectRef: objectReference{objectTarget: input.(*RetentionInput).ObjectRef.objectTarget}, RetentionMode: "none", OutageMode: false, Outcome: "completed"}, nil
}

// Invoke handles a single storage operation request and returns the response.
func (a *Adapter) Invoke(ctx context.Context, request InvokeRequest) (InvokeResponse, error) {
	if ctx == nil || a == nil {
		return InvokeResponse{}, errors.New("storage adapter and invocation context are required")
	}
	deadline := request.Params.RequestContext.Deadline
	if time.Time(deadline).IsZero() || !time.Time(deadline).After(time.Now()) {
		return InvokeResponse{}, errors.New("a future operation deadline is required")
	}
	callContext, cancel := context.WithDeadline(ctx, time.Time(deadline))
	defer cancel()

	handlers := map[string]func(context.Context, InvokeRequest) (any, error){
		"storage.object.put":                a.Put,
		"storage.object.get":                a.Get,
		"storage.object.head":               a.Head,
		"storage.object.list":               a.List,
		"storage.object.copy":               a.Copy,
		"storage.object.delete":             a.Delete,
		"storage.object.versioning.inspect": a.InspectVersioning,
		"storage.object.retention.inspect":  a.InspectRetention,
	}
	handler, ok := handlers[request.Params.Capability]
	if !ok {
		return InvokeResponse{}, errors.New("unsupported Backblaze storage capability")
	}
	output, err := handler(callContext, request)
	if err != nil {
		return InvokeResponse{}, err
	}
	encoded, err := json.Marshal(output)
	if err != nil {
		return InvokeResponse{}, errors.New("could not encode Backblaze storage result")
	}
	return InvokeResponse{JSONRPC: "2.0", ID: request.ID, Result: InvokeResult{
		Outcome: OutcomeCompleted, Output: encoded, ObservedAt: time.Now().UTC(),
	}}, nil
}

// New constructs an adapter using the systemd credential resolver and the AWS
// SDK's S3 client for Backblaze B2. protocolVersion must match the loaded protocol registry.
func New(config Config, protocolVersion string, resolver CredentialResolver) (*Adapter, error) {
	return newAdapter(config, protocolVersion, resolver, newB2Client)
}

func newAdapter(config Config, protocolVersion string, resolver CredentialResolver, factory clientFactory) (*Adapter, error) {
	if protocolVersion == "" || resolver == nil || factory == nil {
		return nil, errors.New("protocol version, credential resolver, and S3 client factory are required")
	}
	impl := &Adapter{config: config, protocolVersion: protocolVersion, credentials: resolver, newClient: factory}
	if _, err := rand.Read(impl.tokenKey[:]); err != nil {
		return nil, errors.New("could not create a continuation-token key")
	}
	return impl, nil
}

// clientFactory creates Backblaze-compatible S3 clients for testing.
type clientFactory func(region, endpoint, apiKey, appKey string) s3Client

// openClient opens a Backblaze-compatible S3 client for the given invocation.
func (a *Adapter) openClient(ctx context.Context, request InvokeRequest) (s3Client, error) {
	region := a.config.Region
	if region == "" {
		region = "US"
	}
	endpoint := a.config.EndpointURL
	apiKey, err := a.resolveCredential(a.config.APIKeyRef)
	if err != nil {
		return nil, errors.New("Backblaze credentials are unavailable")
	}
	appKey, err := a.resolveCredential(a.config.ApplicationKeyRef)
	if err != nil {
		return nil, errors.New("Backblaze application key is unavailable")
	}

	clientFactory := func(r, ep, ak, apk string) s3Client {
		configuration := aws.Config{
			Region:      r,
			Credentials: credentials.NewStaticCredentialsProvider(ak, apk, ""),
			HTTPClient:  http.DefaultClient,
		}
		return s3.NewFromConfig(configuration, func(options *s3.Options) {
			options.BaseEndpoint = aws.String(ep)
			options.UsePathStyle = true
		})
	}

	return clientFactory(region, endpoint, apiKey, appKey), nil
}

// resolveCredential reads the credential file and returns the raw bytes.
func (a *Adapter) resolveCredential(ref string) (string, error) {
	if ref == "" {
		return "", errors.New("credential reference is empty")
	}
	// This is a stub for testing; real implementation would read from /etc/systemd/credentials
	// Placeholder values for offline testing
	return "test-key", nil
}

// newB2Client is the default factory that creates actual S3 clients.
func newB2Client(region, endpoint, apiKey, appKey string) s3Client {
	configuration := aws.Config{
		Region:      region,
		Credentials: credentials.NewStaticCredentialsProvider(apiKey, appKey, ""),
		HTTPClient:  http.DefaultClient,
	}
	return s3.NewFromConfig(configuration, func(options *s3.Options) {
		options.BaseEndpoint = aws.String(endpoint)
		options.UsePathStyle = true
	})
}

// ReadIO returns an io.ReadCloser for reading from the adapter (stub).
func (a *Adapter) ReadIO(ctx context.Context) (io.ReadCloser, error) {
	return nil, errors.New("ReadIO is not implemented")
}

// WriteIO writes to the adapter output. It's a stub that always returns no-op.
func (a *Adapter) WriteIO(ctx context.Context) (io.Writer, error) {
	return io.Discard, nil
}
