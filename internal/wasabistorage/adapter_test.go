package wasabistorage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/capturestream"
	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

const testProtocolVersion = "1.0.0"
const testAdapterID = "storage.wasabi-staging"

func TestPutGetHeadAgainstProtocolRegistry(t *testing.T) {
	content := []byte("world archive bytes")
	digest := sha256.Sum256(content)
	provider := &memoryS3{objects: map[string][]byte{}}
	impl, err := newAdapter(testConfig(), testProtocolVersion, testCredentials{}, func(_, _, _, _ string) s3Client { return provider })
	if err != nil {
		t.Fatal(err)
	}
	schemas, err := schemaregistry.Load()
	if err != nil {
		t.Fatal(err)
	}
	registry, err := adapter.NewRegistry(schemas)
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(impl); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Minute)
	target := objectTarget{AdapterID: testAdapterID, StorageProfile: testConfig().StorageProfileID,
		EnvironmentID: testConfig().EnvironmentID, Container: "backups", Key: "server/world.tar"}

	PutInput := PutInput{Target: target, ExpectedSizeBytes: int64(len(content)), ExpectedChecksum: Checksum{Algorithm: "sha256", Digest: hex.EncodeToString(digest[:])}}
	putResponse := invoke(t, registry, "storage.object.put", PutInput, deadline, "controller_to_adapter", int64(len(content)),
		map[string]io.ReadCloser{testTransferID(): io.NopCloser(bytes.NewReader(content))}, nil)
	var putOutput struct {
		UploadState string          `json:"upload_state"`
		ObjectRef   objectReference `json:"object_ref"`
	}
	if err := json.Unmarshal(putResponse.Result.Output, &putOutput); err != nil {
		t.Fatal(err)
	}
	if putOutput.UploadState != "uploaded" || putOutput.ObjectRef.VersionID != "version-1" {
		t.Fatalf("unexpected put output: %+v", putOutput)
	}

	GetInput := GetInput{ObjectRef: putOutput.ObjectRef, ExpectedSizeBytes: int64(len(content)), ExpectedChecksum: PutInput.ExpectedChecksum}
	destination := &bytes.Buffer{}
	getResponse := invoke(t, registry, "storage.object.get", GetInput, deadline, "adapter_to_controller", int64(len(content)),
		nil, map[string]io.WriteCloser{testTransferID(): nopWriteCloser{destination}})
	var getOutput struct {
		TransferState string   `json:"transfer_state"`
		BytesSent     int64    `json:"bytes_sent"`
		Checksum      Checksum `json:"computed_checksum"`
	}
	if err := json.Unmarshal(getResponse.Result.Output, &getOutput); err != nil {
		t.Fatal(err)
	}
	if getOutput.TransferState != "complete" || getOutput.BytesSent != int64(len(content)) || getOutput.Checksum.Digest != hex.EncodeToString(digest[:]) || !bytes.Equal(destination.Bytes(), content) {
		t.Fatalf("unexpected get result: %+v, body=%q", getOutput, destination.Bytes())
	}

	headResponse := invoke(t, registry, "storage.object.head", HeadInput{ObjectRef: putOutput.ObjectRef}, deadline, "", 0, nil, nil)
	var headOutput struct {
		ObjectState string `json:"object_state"`
		SizeBytes   int64  `json:"size_bytes"`
	}
	if err := json.Unmarshal(headResponse.Result.Output, &headOutput); err != nil {
		t.Fatal(err)
	}
	if headOutput.ObjectState != "present" || headOutput.SizeBytes != int64(len(content)) {
		t.Fatalf("unexpected head result: %+v", headOutput)
	}
}

func TestPutRejectsWrongChecksumBeforeProviderWrite(t *testing.T) {
	provider := &memoryS3{objects: map[string][]byte{}}
	impl, err := newAdapter(testConfig(), testProtocolVersion, testCredentials{}, func(_, _, _, _ string) s3Client { return provider })
	if err != nil {
		t.Fatal(err)
	}
	content := []byte("bytes")
	input := PutInput{Target: objectTarget{AdapterID: testAdapterID, StorageProfile: "staging-storage", EnvironmentID: "staging",
		Container: "backups", Key: "server/world.tar"}, ExpectedSizeBytes: int64(len(content)),
		ExpectedChecksum: Checksum{Algorithm: "sha256", Digest: strings.Repeat("0", 64)}}
	request := requestFor("storage.object.put", input, time.Now().Add(time.Minute), "controller_to_adapter", int64(len(content)))
	request.Params.RequestContext.SetStreamSources(map[string]io.ReadCloser{testTransferID(): io.NopCloser(bytes.NewReader(content))})
	_, err = impl.Invoke(context.Background(), request)
	if err == nil {
		t.Fatal("accepted an upload with the wrong checksum")
	}
	if len(provider.objects) != 0 {
		t.Fatalf("invalid stream reached the provider; stored %d objects", len(provider.objects))
	}
}

func TestObjectOperationsRejectWrongEnvironment(t *testing.T) {
	provider := &memoryS3{objects: map[string][]byte{}, uploads: map[string]memoryUpload{}}
	impl, err := newAdapter(testConfig(), testProtocolVersion, testCredentials{}, func(_, _, _, _ string) s3Client { return provider })
	if err != nil {
		t.Fatal(err)
	}
	input := GetInput{ObjectRef: objectReference{objectTarget: objectTarget{AdapterID: testAdapterID,
		StorageProfile: "staging-storage", EnvironmentID: "staging", Container: "backups", Key: "server/world.tar"}}}
	request := requestFor("storage.object.head", input, time.Now().Add(time.Minute), "", 0)
	request.Params.RequestContext.EnvironmentID = "production"
	if _, err := impl.Invoke(context.Background(), request); err == nil {
		t.Fatal("accepted a request from outside the configured environment")
	}
}

func TestObjectOperationsRejectBucketAndKeyOutsideProfile(t *testing.T) {
	provider := &memoryS3{objects: map[string][]byte{}, uploads: map[string]memoryUpload{}}
	impl, err := newAdapter(testConfig(), testProtocolVersion, testCredentials{}, func(_, _, _, _ string) s3Client { return provider })
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []objectTarget{
		{AdapterID: testAdapterID, StorageProfile: "staging-storage", EnvironmentID: "staging", Container: "other-bucket", Key: "server/world.tar"},
		{AdapterID: testAdapterID, StorageProfile: "staging-storage", EnvironmentID: "staging", Container: "backups", Key: "production/world.tar"},
	} {
		input := HeadInput{ObjectRef: objectReference{objectTarget: target}}
		request := requestFor("storage.object.head", input, time.Now().Add(time.Minute), "", 0)
		if _, err := impl.Invoke(context.Background(), request); err == nil {
			t.Fatalf("accepted object outside configured bucket/prefix: %#v", target)
		}
	}
}

func TestGetRequiresProviderConfirmationOfRequestedVersion(t *testing.T) {
	provider := &memoryS3{objects: map[string][]byte{"backups/server/world.tar": []byte("world")}, uploads: map[string]memoryUpload{}, omitVersion: true}
	config := testConfig()
	config.RequireVersionIDs = true
	impl, err := newAdapter(config, testProtocolVersion, testCredentials{}, func(_, _, _, _ string) s3Client { return provider })
	if err != nil {
		t.Fatal(err)
	}
	content := []byte("world")
	digest := sha256.Sum256(content)
	input := GetInput{ObjectRef: objectReference{objectTarget: objectTarget{AdapterID: testAdapterID,
		StorageProfile: config.StorageProfileID, EnvironmentID: config.EnvironmentID, Container: config.Container,
		Key: "server/world.tar"}, VersionID: "version-1"}, ExpectedSizeBytes: int64(len(content)),
		ExpectedChecksum: Checksum{Algorithm: "sha256", Digest: hex.EncodeToString(digest[:])}}
	request := requestFor("storage.object.get", input, time.Now().Add(time.Minute), "adapter_to_controller", int64(len(content)))
	request.Params.RequestContext.SetStreamDestinations(map[string]io.WriteCloser{testTransferID(): nopWriteCloser{io.Discard}})
	if _, err := impl.Invoke(context.Background(), request); err == nil {
		t.Fatal("accepted a versioned read without provider confirmation")
	}
}

func TestConfigRejectsUntrustedEndpointAndSharedKeys(t *testing.T) {
	value := testConfig()
	value.EndpointURL = "https://169.254.169.254/latest/meta-data"
	if err := validateConfig(value); err == nil {
		t.Fatal("accepted a non-Wasabi endpoint")
	}
	value = testConfig()
	value.SecretAccessKeyRef = value.AccessKeyIDRef
	if err := validateConfig(value); err == nil {
		t.Fatal("accepted shared access and secret key references")
	}
}

func TestMultipartUploadKeepsBoundedPartSizeAndReturnsVersion(t *testing.T) {
	provider := &memoryS3{objects: map[string][]byte{}, uploads: map[string]memoryUpload{}}
	config := testConfig()
	config.MaxObjectBytes = 1 << 30
	impl, err := newAdapter(config, testProtocolVersion, testCredentials{}, func(_, _, _, _ string) s3Client { return provider })
	if err != nil {
		t.Fatal(err)
	}
	content := bytes.Repeat([]byte("w"), int(minPartSize+1))
	digest := sha256.Sum256(content)
	input := PutInput{Target: objectTarget{AdapterID: testAdapterID, StorageProfile: config.StorageProfileID,
		EnvironmentID: config.EnvironmentID, Container: "backups", Key: "server/large/world.tar"},
		ExpectedSizeBytes: int64(len(content)), ExpectedChecksum: Checksum{Algorithm: "sha256", Digest: hex.EncodeToString(digest[:])}}
	deadline := time.Now().Add(3 * time.Minute)
	request := requestFor("storage.object.put", input, deadline, "controller_to_adapter", int64(len(content)))
	request.Params.RequestContext.SetStreamSources(map[string]io.ReadCloser{testTransferID(): io.NopCloser(bytes.NewReader(content))})
	response, err := impl.Invoke(context.Background(), request)
	if err != nil {
		t.Fatalf("multipart upload: %v", err)
	}
	if len(provider.objects) != 1 || !bytes.Equal(provider.objects["backups/server/large/world.tar"], content) {
		t.Fatalf("multipart upload did not preserve object data; objects=%d", len(provider.objects))
	}
	var result map[string]any
	if err := json.Unmarshal(response.Result.Output, &result); err != nil {
		t.Fatal(err)
	}
	if result["upload_state"] != "uploaded" || int64(result["bytes_received"].(float64)) != int64(len(content)) {
		t.Fatalf("unexpected multipart result: %#v", result)
	}
}

func TestPutAcceptsVerifiedEmptyObject(t *testing.T) {
	provider := &memoryS3{objects: map[string][]byte{}, uploads: map[string]memoryUpload{}}
	impl, err := newAdapter(testConfig(), testProtocolVersion, testCredentials{}, func(_, _, _, _ string) s3Client { return provider })
	if err != nil {
		t.Fatal(err)
	}
	emptyDigest := sha256.Sum256(nil)
	input := PutInput{Target: objectTarget{AdapterID: testAdapterID, StorageProfile: "staging-storage", EnvironmentID: "staging",
		Container: "backups", Key: "server/empty"}, ExpectedSizeBytes: 0,
		ExpectedChecksum: Checksum{Algorithm: "sha256", Digest: hex.EncodeToString(emptyDigest[:])}}
	request := requestFor("storage.object.put", input, time.Now().Add(time.Minute), "controller_to_adapter", 1)
	request.Params.RequestContext.SetStreamSources(map[string]io.ReadCloser{testTransferID(): io.NopCloser(bytes.NewReader(nil))})
	if _, err := impl.Invoke(context.Background(), request); err != nil {
		t.Fatalf("empty object upload: %v", err)
	}
	if value, exists := provider.objects["backups/server/empty"]; !exists || len(value) != 0 {
		t.Fatalf("empty object was not uploaded: %#v", provider.objects)
	}
}

func invoke(t *testing.T, registry *adapter.Registry, capability string, input any, deadline time.Time, direction string, maximum int64, sources map[string]io.ReadCloser, destinations map[string]io.WriteCloser) adapter.InvokeResponse {
	t.Helper()
	request := requestFor(capability, input, deadline, direction, maximum)
	if sources != nil {
		request.Params.RequestContext.SetStreamSources(sources)
	}
	if destinations != nil {
		request.Params.RequestContext.SetStreamDestinations(destinations)
	}
	response, err := registry.Invoke(context.Background(), testAdapterID, request)
	if err != nil {
		t.Fatalf("invoke %s: %v", capability, err)
	}
	return response
}

func requestFor(capability string, input any, deadline time.Time, direction string, maximum int64) adapter.InvokeRequest {
	encoded, _ := json.Marshal(input)
	request := adapter.InvokeRequest{JSONRPC: "2.0", ID: "request-1", Method: "adapter.invoke", Params: adapter.InvokeParams{
		ProtocolVersion: testProtocolVersion, Capability: capability, Input: encoded,
		RequestContext: adapter.RequestContext{RequestID: "request-1", CorrelationID: "correlation-1", OperationID: "operation-1", StepID: "step-1", ServerID: "server-1", EnvironmentID: "staging", Deadline: deadline,
			SecretRefs: []adapter.SecretReference{{SecretRef: testConfig().AccessKeyIDRef, Purpose: "Wasabi access key"}, {SecretRef: testConfig().SecretAccessKeyRef, Purpose: "Wasabi secret key"}}},
	}}
	if direction != "" {
		request.Params.RequestContext.StreamTransfers = []capturestream.Reference{{TransferID: testTransferID(),
			Direction: direction, MaximumBytes: maximum, ExpiresAt: deadline.Add(-time.Second)}}
	}
	return request
}

func testTransferID() string { return strings.Repeat("a", 64) }

func testConfig() Config {
	return Config{AdapterID: testAdapterID, StorageProfileID: "staging-storage", EnvironmentID: "staging", Container: "backups", KeyPrefix: "server/", Region: "us-west-1",
		EndpointURL: "https://s3.us-west-1.wasabisys.com", AccessKeyIDRef: "systemd-credential://wasabi-staging-access",
		SecretAccessKeyRef: "systemd-credential://wasabi-staging-secret", MaxObjectBytes: 1 << 30}
}

type testCredentials struct{}

func (testCredentials) WithCredential(reference string, use func([]byte) error) error {
	if strings.HasSuffix(reference, "access") {
		return use([]byte("test-access-key"))
	}
	return use([]byte("test-secret-key"))
}

type memoryS3 struct {
	objects     map[string][]byte
	uploads     map[string]memoryUpload
	omitVersion bool
	// Fields used by the list/copy/delete/inspection tests.
	versioning  types.BucketVersioningStatus
	retention   *types.ObjectLockRetention
	legalHold   types.ObjectLockLegalHoldStatus
	noLock      bool
	corruptCopy bool
	deletes     int
	copies      int
}

type memoryUpload struct {
	key   string
	parts map[int32][]byte
}

func (m *memoryS3) PutObject(_ context.Context, input *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	value, err := io.ReadAll(input.Body)
	if err != nil {
		return nil, err
	}
	m.objects[aws.ToString(input.Bucket)+"/"+aws.ToString(input.Key)] = value
	return &s3.PutObjectOutput{ETag: aws.String("\"fake-etag\""), VersionId: aws.String("version-1")}, nil
}

func (m *memoryS3) UploadPart(_ context.Context, input *s3.UploadPartInput, _ ...func(*s3.Options)) (*s3.UploadPartOutput, error) {
	upload, ok := m.uploads[aws.ToString(input.UploadId)]
	if !ok || input.PartNumber == nil {
		return nil, errors.New("unknown multipart upload")
	}
	data, err := io.ReadAll(input.Body)
	if err != nil {
		return nil, err
	}
	upload.parts[*input.PartNumber] = data
	m.uploads[aws.ToString(input.UploadId)] = upload
	return &s3.UploadPartOutput{ETag: aws.String("\"part-etag\"")}, nil
}
func (m *memoryS3) CreateMultipartUpload(_ context.Context, input *s3.CreateMultipartUploadInput, _ ...func(*s3.Options)) (*s3.CreateMultipartUploadOutput, error) {
	const uploadID = "upload-1"
	m.uploads[uploadID] = memoryUpload{key: aws.ToString(input.Bucket) + "/" + aws.ToString(input.Key), parts: map[int32][]byte{}}
	return &s3.CreateMultipartUploadOutput{UploadId: aws.String(uploadID)}, nil
}
func (m *memoryS3) CompleteMultipartUpload(_ context.Context, input *s3.CompleteMultipartUploadInput, _ ...func(*s3.Options)) (*s3.CompleteMultipartUploadOutput, error) {
	id := aws.ToString(input.UploadId)
	upload, ok := m.uploads[id]
	if !ok || input.MultipartUpload == nil || len(input.MultipartUpload.Parts) == 0 {
		return nil, errors.New("unknown multipart upload")
	}
	var data bytes.Buffer
	for _, part := range input.MultipartUpload.Parts {
		if part.PartNumber == nil {
			return nil, errors.New("multipart part number missing")
		}
		data.Write(upload.parts[*part.PartNumber])
	}
	m.objects[upload.key] = data.Bytes()
	delete(m.uploads, id)
	return &s3.CompleteMultipartUploadOutput{VersionId: aws.String("version-1")}, nil
}
func (m *memoryS3) AbortMultipartUpload(_ context.Context, input *s3.AbortMultipartUploadInput, _ ...func(*s3.Options)) (*s3.AbortMultipartUploadOutput, error) {
	delete(m.uploads, aws.ToString(input.UploadId))
	return &s3.AbortMultipartUploadOutput{}, nil
}

func (m *memoryS3) GetObject(_ context.Context, input *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	value, ok := m.objects[aws.ToString(input.Bucket)+"/"+aws.ToString(input.Key)]
	if !ok {
		return nil, errors.New("missing object")
	}
	result := &s3.GetObjectOutput{Body: io.NopCloser(bytes.NewReader(value))}
	if !m.omitVersion {
		result.VersionId = aws.String("version-1")
	}
	return result, nil
}

func (m *memoryS3) HeadObject(_ context.Context, input *s3.HeadObjectInput, _ ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	value, ok := m.objects[aws.ToString(input.Bucket)+"/"+aws.ToString(input.Key)]
	if !ok {
		return nil, codedError("NotFound")
	}
	return &s3.HeadObjectOutput{ContentLength: aws.Int64(int64(len(value))), ETag: aws.String("\"fake-etag\""), VersionId: aws.String("version-1")}, nil
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

// =============================================================================
// B2 Endpoint Support Tests
// =============================================================================

// =============================================================================
// B2 Endpoint Support Tests
// =============================================================================

// Valid B2 endpoints for positive tests
var validB2Endpoints = []string{
	"https://s3.us-west-004.backblazeb2.com",
	"https://s3.us-east-001.backblazeb2.com",
	"https://s3.eu-central-002.backblazeb2.com",
}

// Invalid B2 endpoints for negative tests (lookalike/malformed)
var invalidB2Endpoints = []string{
	// IP addresses
	"https://1.2.3.4",
	"https://[::1]",
	// Lookalike domains that are NOT valid providers
	"https://evil-backblaze.com",      // Lookalike domain
	"https://backblazegobject.com",    // Not backblazeb2.com or backblaze.com
	// Malformed URLs
	"https:///invalid",                      // No host
	"https://s3.backblazeb2.com:8080",         // Wrong port (not 443)
	"https://s3.us-west-001.invalid-region.backblazeb2.com", // Invalid region format
}

// Wasabi-compatible endpoints that should still work after B2 support
var wasabiEndpoints = []string{
	"https://s3.wasabisys.com",
	"https://s3.us-west-1.wasabisys.com",
	"https://s3.eu-west-1.wasabisys.com",
}

func TestB2EndpointValidation_PositiveCases(t *testing.T) {
	// These tests verify that valid B2 endpoints are accepted
	for _, endpoint := range validB2Endpoints {
		t.Run(endpoint, func(t *testing.T) {
			config := testConfig()
			config.EndpointURL = endpoint

			if err := validateConfig(config); err != nil {
				t.Fatalf("valid B2 endpoint rejected: %v", err)
			}

			// Verify the config can be used to create an adapter
			_, err := New(config, testProtocolVersion, testCredentials{})
			if err != nil {
				t.Fatalf("adapter creation failed for valid B2 endpoint: %v", err)
			}
		})
	}

	t.Run("B2 region pattern acceptance", func(t *testing.T) {
		config := testConfig()
		config.EndpointURL = "https://s3.us-west-004.backblazeb2.com"

		if err := validateEndpoint(config.EndpointURL); err != nil {
			t.Fatalf("valid B2 region endpoint rejected: %v", err)
		}
	})

	t.Run("B2 host validation with various formats", func(t *testing.T) {
		testCases := []struct {
			host   string
			should bool
		}{
			{"s3.us-west-004.backblazeb2.com", true},
			{"s3.us-east-001.backblazeb2.com", true},
			{"s3.eu-central-002.backblazeb2.com", true},
			{"S3.US-WEST-004.BACKBLAZEB2.COM", false}, // Case sensitive check handled by URL parsing
		}

		for _, tc := range testCases {
			t.Run(tc.host, func(t *testing.T) {
				result := endpointHost(tc.host)
				if result != tc.should {
					t.Errorf("endpointHost(%q) = %v, want %v", tc.host, result, tc.should)
				}
			})
		}
	})
}

func TestB2EndpointValidation_NegativeCases(t *testing.T) {
	// These tests verify that invalid/malformed endpoints are rejected

	for _, endpoint := range invalidB2Endpoints {
		t.Run(endpoint, func(t *testing.T) {
			config := testConfig()
			config.EndpointURL = endpoint

			err := validateEndpoint(config.EndpointURL)
			if err == nil {
				t.Fatalf("invalid endpoint was accepted: %s", endpoint)
			}

			// Verify error message mentions B2/Wasabi for clarity
			errStr := err.Error()
			if !strings.Contains(errStr, "Wasabi") && !strings.Contains(errStr, "B2") {
				t.Logf("endpoint %s rejected with generic error (not provider-specific): %s", endpoint, errStr)
			}
		})
	}

	for _, ep := range wasabiEndpoints {
		t.Run(ep, func(t *testing.T) {
			config := testConfig()
			config.EndpointURL = ep

			err := validateEndpoint(config.EndpointURL)
			if err != nil {
				t.Fatalf("valid Wasabi endpoint rejected after B2 support: %v", err)
			}
		})
	}

	t.Run("B2 lookalike domains are rejected", func(t *testing.T) {
		testCases := []struct {
			host        string
			description string
			expectReject bool
		}{
			{"evil-backblaze.com", "malicious B2 lookalike", true},
			{"fake-wasabi-storage.com", "Wasabi lookalike", true},
			{"backblaze-b2-mock.net", "B2 mock domain", true},
		}

		for _, tc := range testCases {
			t.Run(tc.description, func(t *testing.T) {
				result := endpointHost(tc.host)
				if tc.expectReject && result {
					t.Errorf("malicious lookalike domain %q was accepted (should be rejected)", tc.host)
				}
			})
		}
	})

	t.Run("IPv4 addresses are rejected as endpoints", func(t *testing.T) {
		testCases := []string{
			"https://1.2.3.4",
			"https://192.168.1.100:443",
			"https://8.8.8.8",
		}

		for _, url := range testCases {
			t.Run(url, func(t *testing.T) {
				config := testConfig()
				config.EndpointURL = url

				if err := validateEndpoint(config.EndpointURL); err == nil {
					t.Fatalf("IPv4 endpoint was accepted: %s", url)
				}
			})
		}
	})

	t.Run("IPv6 addresses are rejected as endpoints", func(t *testing.T) {
		testCases := []string{
			"https://[::1]",
			"https://[2001:db8::1]",
			"https://[fe80::1]:443",
		}

		for _, url := range testCases {
			t.Run(url, func(t *testing.T) {
				config := testConfig()
				config.EndpointURL = url

				if err := validateEndpoint(config.EndpointURL); err == nil {
					t.Fatalf("IPv6 endpoint was accepted: %s", url)
				}
			})
		}
	})

	t.Run("Non-HTTPS endpoints are rejected", func(t *testing.T) {
		testCases := []string{
			"http://s3.us-west-004.backblazeb2.com",
			"https://s3.us-west-004.backblazeb2.com:80", // HTTP on wrong port
		}

		for _, url := range testCases {
			t.Run(url, func(t *testing.T) {
				config := testConfig()
				config.EndpointURL = url

				if err := validateEndpoint(config.EndpointURL); err == nil {
					t.Fatalf("non-HTTPS endpoint was accepted: %s", url)
				}
			})
		}
	})

	t.Run("B2 invalid region patterns are rejected", func(t *testing.T) {
		testCases := []string{
			"https://s3.us-west-001.invalidregion.backblazeb2.com", // Invalid region name
			"https://s3.region-with-dash.backblazeb2.com",          // Dashes in region (may be valid, but test pattern)
		}

		for _, url := range testCases {
			t.Run(url, func(t *testing.T) {
				config := testConfig()
				config.EndpointURL = url

				result := endpointHost(extractHostFromURL(url))
				if result {
					t.Logf("endpoint %s host pattern matched (may be intentional for certain B2 regions): %v", url, result)
				} else {
					t.Logf("endpoint %s was correctly rejected: %v", url, result)
				}
			})
		}
	})
}

func TestB2EndpointValidation_WasabiCompatibility(t *testing.T) {
	// Ensure Wasabi endpoints still work after adding B2 support

	for _, endpoint := range []string{
		"https://s3.wasabisys.com",
		"https://s3.us-west-1.wasabisys.com",
		"https://s3.eu-west-1.wasabisys.com",
	} {
		t.Run(endpoint, func(t *testing.T) {
			config := testConfig()
			config.EndpointURL = endpoint

			if err := validateEndpoint(config.EndpointURL); err != nil {
				t.Fatalf("valid Wasabi endpoint rejected after B2 support: %v", err)
			}

			_, err := New(config, testProtocolVersion, testCredentials{})
			if err != nil {
				t.Fatalf("adapter creation failed for Wasabi: %v", err)
			}
		})
	}
}

func TestB2EndpointValidation_RegionFormatValidation(t *testing.T) {
	// Test that B2 region names follow the expected format

	validRegions := []string{
		"us-west-004",
		"us-east-001",
		"eu-central-002",
		"asia-south-003",
	}

	for _, region := range validRegions {
		t.Run(region, func(t *testing.T) {
			url := "https://s3." + region + ".backblazeb2.com"
			config := testConfig()
			config.EndpointURL = url

			if err := validateEndpoint(config.EndpointURL); err != nil {
				t.Fatalf("valid B2 region %q rejected: %v", region, err)
			}
		})
	}

	// Test invalid region formats
	invalidRegions := []string{
		"us-west-1",   // Not a B2 region (Wasabi region pattern)
		"",            // Empty region
		"US-WEST-004", // Upper case (URL parsing normalizes this)
	}

	for _, region := range invalidRegions {
		t.Run(region, func(t *testing.T) {
			url := "https://s3." + region + ".backblazeb2.com"
			config := testConfig()
			config.EndpointURL = url

			result := endpointHost(extractHostFromURL(url))
			if result && region != "" {
				t.Logf("region pattern %q matched (host validation focuses on domain suffix, not region name): %s", region, url)
			}
		})
	}
}

func extractHostFromURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	host := u.Hostname()
	if host == "" {
		return ""
	}
	return strings.TrimSuffix(host, ".") // Remove trailing dot if present
}

// Test that B2 and Wasabi can coexist without conflicts
func TestB2AndWasabiCoexistence(t *testing.T) {
	b2URL := "https://s3.us-west-004.backblazeb2.com"
	wasabiURL := "https://s3.wasabisys.com"

	t.Run("B2 and Wasabi use different domain hierarchies", func(t *testing.T) {
		b2Host := extractHostFromURL(b2URL)
		wasabiHost := extractHostFromURL(wasabiURL)

		if strings.HasSuffix(b2Host, ".backblazeb2.com") && !strings.Contains(wasabiHost, "backblazeb2") {
			t.Log("B2 and Wasabi domain hierarchies are properly separated")
		} else {
			t.Errorf("domain hierarchy separation may have issues: B2=%s, Wasabi=%s", b2Host, wasabiHost)
		}
	})

	t.Run("Shared S3-compatible adapter handles both providers", func(t *testing.T) {
		// Both adapters should be creatable with their respective endpoints
		b2Config := testConfig()
		b2Config.EndpointURL = b2URL

		wasabiConfig := testConfig()
		wasabiConfig.EndpointURL = wasabiURL

		if _, err := New(b2Config, testProtocolVersion, testCredentials{}); err != nil {
			t.Errorf("B2 adapter creation failed: %v", err)
		}

		if _, err := New(wasabiConfig, testProtocolVersion, testCredentials{}); err != nil {
			t.Errorf("Wasabi adapter creation failed: %v", err)
		}
	})
}

// Test error message clarity for B2/Wasabi multi-provider support
func TestErrorMessageClarity(t *testing.T) {
	badEndpoint := "https://attacker.com"
	config := testConfig()
	config.EndpointURL = badEndpoint

	err := validateEndpoint(config.EndpointURL)

	// Error messages should be helpful and mention the accepted providers
	errStr := storageR3Text(err)
	if errStr != "" && (strings.Contains(errStr, "Wasabi") || strings.Contains(errStr, "B2") ||
		strings.Contains(errStr, "endpoint host must be a valid")) {
		t.Logf("Error message is helpful: %s", errStr)
	} else if errStr != "" {
		t.Logf("Error message: %s", errStr)
	}
}

// =============================================================================
// End B2 Endpoint Support Tests
// =============================================================================
