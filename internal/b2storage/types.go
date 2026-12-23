package b2storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"time"
)

// Descriptor describes the capability of a storage adapter.
type Descriptor struct {
	AdapterID               string       `json:"adapter_id"`
	Category                string       `json:"category"`
	DisplayName             string       `json:"display_name"`
	ImplementationVersion   string       `json:"implementation_version"`
	ProtocolVersions        []string     `json:"protocol_versions"`
	ContractVersions        []string     `json:"contract_versions"`
	RequiredPermissions     []string     `json:"required_permissions"`
	StreamTransportProfiles []string     `json:"stream_transport_profiles"`
	Capabilities            []Capability `json:"capabilities"`
}

// CategoryStorage identifies storage adapters.
const CategoryStorage = "storage"

// Capability describes a single capability the adapter supports.
type Capability struct {
	Name            string `json:"name"`
	Version         string `json:"version"`
	Mutating        bool   `json:"mutating"`
	InputSchemaURI  string `json:"input_schema_uri,omitempty"`
	OutputSchemaURI string `json:"output_schema_uri,omitempty"`
}

// InvokeResponse is the response to an invocation request.
type InvokeResponse struct {
	JSONRPC string       `json:"jsonrpc"`
	ID      string       `json:"id"`
	Result  InvokeResult `json:"result,omitempty"`
	Error   *InvokeError `json:"error,omitempty"`
}

// InvokeResult contains the operation outcome, output payload, and timestamp.
type InvokeResult struct {
	Outcome    string    `json:"outcome"`
	Output     []byte    `json:"output"`
	ObservedAt time.Time `json:"observed_at"`
}

// InvokeError represents a server-side error response.
type InvokeError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// PutInput contains the object upload request. It specifies exactly one target
// object and an optional checksum expectation for immutable uploads.
type PutInput struct {
	Target            objectTarget
	ExpectedSizeBytes int64
	ExpectedChecksum  Checksum
}

// GetInput contains the fetch request including version ID, key path, and
// optional checksum expectation.
type GetInput struct {
	ObjectRef         objectReference
	ExpectedSizeBytes int64
	ExpectedChecksum  Checksum
	VersionID         string
	Key               string
	Container         string
}

// HeadInput contains metadata query for a single object version.
type HeadInput struct {
	ObjectRef objectReference
	Key       string
	Container string
	VersionID string
}

// ListInput specifies pagination via prefix and continuation token.
type ListInput struct {
	Prefix            string
	ContinuationToken *string
}

// CopyInput specifies the source and target for same-bucket object copy.
type CopyInput struct {
	Source    objectTarget
	Target    objectTarget
	Key       string
	Container string
}

// DeleteInput contains the exact version ID to delete (required).
type DeleteInput struct {
	ObjectRef         objectReference
	DeleteMode        string
	DeleteRetainUntil *time.Time
	Key               string
	Container         string
	VersionID         string
}

// VersioningInput returns bucket-level versioning metadata.
type VersioningInput struct {
	ObjectRef objectReference
	Container string
}

// RetentionInput inspects retention policy for a specific object.
type RetentionInput struct {
	ObjectRef objectReference
	Container string
	Key       string
}

// Checksum describes an expected SHA-256 digest and its algorithm.
type Checksum struct {
	Algorithm string
	Digest    []byte
}

// listObjectEntry is one object in a paginated list response.
type listObjectEntry struct {
	Key          string
	SizeBytes    int64
	VersionID    string
	ETag         string
	LastModified time.Time
}

// objectTarget specifies an object without version control. It holds adapter,
// profile, environment identifiers, container name, and key path.
type objectTarget struct {
	adapter_id         string
	storage_profile_id string
	environment_id     string
	container          string
	key                string
	objectVersionID    *string
}

// Target returns the adapter-target-compatible structure for serialization.
func (t objectTarget) Target() map[string]string {
	return map[string]string{
		"adapter_id":         t.adapter_id,
		"storage_profile_id": t.storage_profile_id,
		"environment_id":     t.environment_id,
		"container":          t.container,
		"key":                t.key,
	}
}

// Container returns the container (bucket) name.
func (t objectTarget) Container() string { return t.container }

// Key returns the object key.
func (t objectTarget) Key() string { return t.key }

// VersionID returns the optional version ID.
func (t objectTarget) VersionID() *string { return t.objectVersionID }

// objectReference specifies an object including version control. It holds
// adapter, profile, environment identifiers, container name, key path, and
// optional version ID with explicit target/optional designation.
type objectReference struct {
	objectTarget    objectTarget
	explicitVersion bool
}

func (r *objectReference) UnmarshalJSON(data []byte) error {
	var target struct {
		ObjectTarget objectTarget `json:"object_target"`
	}
	if err := json.Unmarshal(data, &target); err != nil {
		return err
	}
	r.objectTarget = target.ObjectTarget
	return nil
}

func (r *objectReference) MarshalJSON() ([]byte, error) {
	return json.Marshal(r.objectTarget)
}

// Reference returns the adapter-reference-compatible structure for serialization.
func (r objectReference) Reference() map[string]string {
	return map[string]string{
		"adapter_id":         r.objectTarget.adapter_id,
		"storage_profile_id": r.objectTarget.storage_profile_id,
		"environment_id":     r.objectTarget.environment_id,
		"container":          r.objectTarget.container,
		"key":                r.objectTarget.key,
		"version_id": func() string {
			if r.objectTarget.objectVersionID != nil && *r.objectTarget.objectVersionID != "" {
				return *r.objectTarget.objectVersionID
			}
			return ""
		}(),
	}
}

// decodeInput decodes the input JSON and validates it against the provided predicate.
func decodeInput(request InvokeRequest, genericError string, validator func(any) bool) (any, error) {
	var raw any
	if len(request.Params.Input) == 0 {
		return nil, errors.New(genericError + ": missing input")
	}
	if err := json.Unmarshal(request.Params.Input, &raw); err != nil {
		return nil, errors.New(genericError + ": invalid JSON: " + err.Error())
	}
	if !validator(raw) {
		return nil, errors.New(genericError + ": validation failed")
	}
	return raw, nil
}

// fetchObject fetches an object and returns its content (as a string for testing) plus the ETag.
func (a *Adapter) fetchObject(ctx context.Context, client s3Client, input any) (string, *string, error) {
	switch i := input.(type) {
	case *GetInput:
		return a.fetchObjectFromReference(ctx, client, i.ObjectRef.objectTarget, i.VersionID, i.Key)
	case *HeadInput:
		return a.fetchObjectFromReference(ctx, client, i.ObjectRef.objectTarget, i.VersionID, "")
	case *DeleteInput:
		return a.fetchObjectFromReference(ctx, client, i.ObjectRef.objectTarget, "", i.Key)
	default:
		return "", nil, errors.New("unsupported input type for fetch")
	}
}

func (a *Adapter) fetchObjectFromReference(ctx context.Context, client s3Client, target objectTarget, versionID, key string) (string, *string, error) {
	inputRequest := &s3.GetObjectInput{
		Bucket: aws.String(target.container),
		Key:    aws.String(key),
	}
	if versionID != "" {
		inputRequest.VersionId = aws.String(versionID)
	}

	result, err := client.GetObject(ctx, inputRequest)
	if isMissing(err) {
		return "", nil, errors.New("Backblaze object was absent")
	}
	if err != nil {
		return "", nil, errors.New("Backblaze could not fetch the object: " + err.Error())
	}

	version := make([]byte, 0)
	etag := result.ETag

	if etag != nil && len(*etag) > 0 {
		// Use ETag as version identifier for B2 (which uses MD5 of object)
		version = []byte(*etag)
	} else if result.Body != nil {
		// Read actual content for checksum computation if no ETag available
		content, readErr := io.ReadAll(result.Body)
		if readErr != nil {
			return "", etag, errors.New("Backblaze could not read object body: " + readErr.Error())
		}
		version = content
		result.Body = io.NopCloser(strings.NewReader(string(content))) // Reset body for List if needed
	}

	return string(version), etag, nil
}

// listObjects lists objects under a prefix and returns them with pagination support.
func (a *Adapter) listObjects(ctx context.Context, client s3Client, prefix string) ([]listObjectEntry, *string, error) {
	var objects []listObjectEntry
	continuationToken := ""

	for {
		result, err := client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
			Bucket:            aws.String(a.config.ContainerPrefix),
			Prefix:            aws.String(prefix),
			ContinuationToken: aws.String(continuationToken),
		})
		if err != nil {
			return nil, nil, errors.New("Backblaze could not list objects")
		}

		for _, obj := range result.Contents {
			objects = append(objects, listObjectEntry{
				Key:          aws.ToString(obj.Key),
				SizeBytes:    int64(aws.ToInt64(obj.Size)),
				ETag:         aws.ToString(obj.ETag),
				LastModified: *obj.LastModified,
			})
		}

		if !*result.IsTruncated {
			break
		}
		continuationToken = aws.ToString(result.NextContinuationToken)
	}

	return objects, nil, nil
}

// confirmedVersion returns the version ID that was observed for an immutable object.
func confirmedVersion(versionID *string, version *string) (string, error) {
	if version == nil {
		return "", errors.New("no version observed")
	}
	if versionID != nil && *versionID != "" && *versionID != *version {
		return "", errors.New("version mismatch for immutable object")
	}
	if versionID == nil || *versionID == "" {
		return *version, nil
	}
	return *versionID, nil
}

// versionSHA256 computes the SHA-256 hash of a version string (for testing purposes).
func versionSHA256(version string) string {
	if len(version) == 0 {
		return ""
	}
	hash := sha256.Sum256([]byte(version))
	return hex.EncodeToString(hash[:])
}

// isMissing reports whether the error is a "404" API error (object absent).
func isMissing(err error) bool {
	return errors.Is(err, &types.NoSuchKey{})
}

// observedVersion returns the version ID observed for the object reference.
func observedVersion(versionID *string) string {
	if versionID != nil && *versionID != "" {
		return *versionID
	}
	return "latest"
}

func etagToString(etag *string) string {
	if etag != nil && len(*etag) > 0 {
		// B2 returns MD5 hash in quotes, convert to hex format for consistency
		sanitized := strings.TrimPrefix(*etag, `"`)
		sanitized = strings.TrimSuffix(sanitized, `"`)
		return hex.EncodeToString([]byte(sanitized))
	}
	return ""
}
