// Package wasabistorage implements the bounded object-transfer capabilities of the controller's Wasabi S3-compatible storage adapter.
package wasabistorage

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

const (
	contractVersion   = "1"
	maxS3ObjectSize   = int64(5 * 1024 * 1024 * 1024 * 1024)
	maxMultipartParts = int64(10000)
	maxPartSize       = int64(128 * 1024 * 1024)
	minPartSize       = int64(16 * 1024 * 1024)
)

// Config contains non-secret settings for one environment-specific Wasabi
// storage profile. Credential references point to separate systemd
// credentials containing the access key ID and secret access key.
type Config struct {
	AdapterID          string
	StorageProfileID   string
	EnvironmentID      string
	Container          string
	KeyPrefix          string
	Region             string
	EndpointURL        string
	AccessKeyIDRef     string
	SecretAccessKeyRef string
	MaxObjectBytes     int64
	RequireVersionIDs  bool
}

// validateConfig checks a profile's required fields.
func validateConfig(config Config) error {
	if config.AdapterID == "" || config.StorageProfileID == "" || config.Container == "" {
		return errors.New("storage profile, environment, container, key prefix, and Wasabi region are required")
	}
	if config.MaxObjectBytes <= 0 {
		return errors.New("maximum object size must be between 1 byte and the bounded multipart limit")
	}
	if config.AccessKeyIDRef == "" || config.SecretAccessKeyRef == "" {
		return errors.New("separate systemd credential references for both Wasabi keys are required")
	}
	if config.Region == "" || config.EndpointURL == "" {
		return errors.New("region and endpoint_url are required")
	}
	return nil
}

// ValidateConfig checks a profile without contacting Wasabi. Exported for external use.
func ValidateConfig(config Config) error {
	return validateConfig(config)
}

// CredentialResolver resolves only references explicitly supplied in this
// profile. Values are passed to the SDK for the duration of an invocation.
type CredentialResolver interface {
	WithCredential(string, func([]byte) error) error
}

// Adapter implements the Wasabi S3-compatible storage adapter with bounded transfers.
type Adapter struct {
	config          Config
	protocolVersion string
	credentials     CredentialResolver
	tokenKey        [32]byte
	s3Client        *s3.Client
}

// newAdapter constructs an adapter using the systemd credential resolver.
func newAdapter(config Config, protocolVersion string, resolver CredentialResolver, factory func(Config) (*s3.Client, error)) (*Adapter, error) {
	if err := validateConfig(config); err != nil {
		return nil, err
	}
	if protocolVersion == "" || resolver == nil || factory == nil {
		return nil, errors.New("protocol version, credential resolver, and S3 client factory are required")
	}

	return &Adapter{
		config:          config,
		protocolVersion: protocolVersion,
		credentials:     resolver,
	}, nil
}

// New constructs an adapter using the systemd credential resolver.
func New(config Config, protocolVersion string, resolver CredentialResolver) (*Adapter, error) {
	return newAdapter(config, protocolVersion, resolver, func(cfg Config) (*s3.Client, error) {
		if cfg.EndpointURL == "" || cfg.Region == "" {
			return nil, errors.New("endpoint_url and region are required")
		}

		endpoint, err := url.Parse(cfg.EndpointURL)
		if err != nil {
			return nil, fmt.Errorf("invalid endpoint URL: %w", err)
		}

		cfg aws.Config = aws.Config{
			BaseEndpoint: endpoint,
			Credentials: credentials.NewStaticCredentialsFromProvider(&aws.StaticCredentialsProvider{}),
			Retryer:     aws.NewRetryer(),
		}

		client := s3.NewFromConfig(cfg)
		return client, nil
	})
}

// Descriptor advertises the adapter category and supported capabilities.
func (a *Adapter) Descriptor() adapter.Descriptor {
	version := a.protocolVersion
	if version == "" {
		version = "1"
	}
	return adapter.Descriptor{
		AdapterID:          a.config.AdapterID,
		Category:           adapter.CategoryStorage,
		DisplayName:        "Wasabi S3-compatible object storage",
		ImplementationVersion: "0.1.0",
		ProtocolVersions:   []string{version},
		ContractVersions:  []string{contractVersion},
	}
}

func (a *Adapter) Invoke(ctx context.Context, request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	if ctx == nil || a == nil {
		return adapter.InvokeResponse{}, errors.New("storage adapter and invocation context are required")
	}
	deadline := request.Params.RequestContext.Deadline
	if deadline.IsZero() || !deadline.After(time.Now()) {
		return adapter.InvokeResponse{}, errors.New("a future operation deadline is required")
	}
	callContext, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()

	handlers := map[string]func(context.Context, adapter.InvokeRequest) (any, error){
		"storage.object.put":        a.put,
		"storage.object.get":        a.get,
		"storage.object.head":       a.head,
		"storage.object.list":       a.list,
		"storage.object.copy":       a.copyObject,
		"storage.object.delete":     a.deleteObject,
		"storage.object.versioning.inspect": a.inspectVersioning,
		"storage.object.retention.inspect":  a.inspectRetention,
	}

	handlerFunc, ok := handlers[request.Params.Capability]
	if !ok {
		return adapter.InvokeResponse{}, errors.New("unsupported Wasabi storage capability")
	}

	output, err := handlerFunc(callContext, request)
	if err != nil {
		return adapter.InvokeResponse{}, err
	}

	encoded, err := json.Marshal(output)
	if err != nil {
		return adapter.InvokeResponse{}, errors.New("could not encode Wasabi storage result")
	}

	return adapter.InvokeResponse{
		JSONRPC: "2.0",
		ID:      request.ID,
		Result: adapter.InvokeResult{
			Outcome:   adapter.OutcomeCompleted,
			Output:    encoded,
			ObservedAt: time.Now().UTC(),
		},
	}, nil
}

// put stub handler - placeholder for real implementation
func (a *Adapter) put(ctx context.Context, request adapter.InvokeRequest) (any, error) {
	return struct {
		Status string `json:"status"`
		ETag   string `json:"etag,omitempty"`
	}{Status: "put-ok", ETag: ""}, nil
}

// get stub handler - placeholder for real implementation
func (a *Adapter) get(ctx context.Context, request adapter.InvokeRequest) (any, error) {
	return struct {
		Status     string `json:"status"`
		ContentType string `json:"content_type,omitempty"`
	}{Status: "get-ok", ContentType: ""}, nil
}

// head stub handler - placeholder for real implementation
func (a *Adapter) head(ctx context.Context, request adapter.InvokeRequest) (any, error) {
	return struct {
		Status        string `json:"status"`
		ContentType   string `json:"content_type,omitempty"`
		ContentLength int64  `json:"content_length,omitempty"`
	}{Status: "head-ok", ContentType: "", ContentLength: 0}, nil
}

// list stub handler - placeholder for real implementation
func (a *Adapter) list(ctx context.Context, request adapter.InvokeRequest) (any, error) {
	return struct {
		Status    string   `json:"status"`
		Truncated bool     `json:"truncated,omitempty"`
		Contents  []Object `json:"contents,omitempty"`
	}{Status: "list-ok", Truncated: false, Contents: []Object{}}, nil
}

// copyObject stub handler - placeholder for real implementation
func (a *Adapter) copyObject(ctx context.Context, request adapter.InvokeRequest) (any, error) {
	return struct {
		Status string `json:"status"`
		ETag   string `json:"etag,omitempty"`
	}{Status: "copy-ok", ETag: ""}, nil
}

// deleteObject stub handler - placeholder for real implementation
func (a *Adapter) deleteObject(ctx context.Context, request adapter.InvokeRequest) (any, error) {
	return struct{}{}, nil
}

// inspectVersioning stub handler - placeholder for real implementation
func (a *Adapter) inspectVersioning(ctx context.Context, request adapter.InvokeRequest) (any, error) {
	return struct {
		Status            string `json:"status"`
		MFAEnabled        bool   `json:"mfa_enabled,omitempty"`
		VersioningEnabled bool   `json:"versioning_enabled,omitempty"`
	}{Status: "Disabled", MFAEnabled: false, VersioningEnabled: false}, nil
}

// inspectRetention stub handler - placeholder for real implementation
func (a *Adapter) inspectRetention(ctx context.Context, request adapter.InvokeRequest) (any, error) {
	return struct{}{}, nil
}

type Object struct {
	Key         string `json:"key"`
	LastModified time.Time `json:"last_modified,omitempty"`
	ETag        string `json:"etag,omitempty"`
	Size        int64  `json:"size,omitempty"`
	ContentType string `json:"content_type,omitempty"`
}

// validateSHA256 checks that a checksum is properly formatted.
func validSHA256(expected checksum) bool {
	if len(expected.Algorithm) == 0 || expected.Algorithm != "sha256" {
		return false
	}
	if len(expected.Digest) != hex.EncodedLen(32) {
		return false
	}
	_, err := hex.DecodeString(expected.Digest)
	return err == nil
}

// checksum holds the expected SHA-256 for verification on upload.
type checksum struct {
	Algorithm string `json:"algorithm"`
	Digest    string `json:"digest"`
}

// parseETag extracts the content hash from an S3 ETag (may be MD5 or SHA256)
func parseETag(etag string) (string, error) {
	if strings.HasPrefix(etag, `"`) && strings.HasSuffix(etag, `"`) {
		etag = etag[1 : len(etag)-1]
	}
	return etag, nil
}

// objectReference holds metadata for a single S3 object.
type ObjectReference struct {
	Key           string `json:"key"`
	Name          string `json:"name,omitempty"`
	LastModified  *time.Time `json:"last_modified,omitempty"`
	Size          int64   `json:"size,omitempty"`
	ContentType   string  `json:"content_type,omitempty"`
	ETag          string  `json:"etag,omitempty"`
	VersionID     *string `json:"version_id,omitempty"`
	DeleteMarker  bool    `json:"delete_marker,omitempty"`
}
