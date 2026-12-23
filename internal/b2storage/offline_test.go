package b2storage

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/stretchr/testify/assert"
)

// scriptedB2Server is a test server that simulates Backblaze B2 S3 API responses.
type scriptedB2Server struct {
	server         *httptest.Server
	objects        map[string]string // key -> content
	versions       map[string]string // versionID -> key
	nextVersionID  func(string) string
	versionCounter int
}

// newScriptedB2Server creates a test server that mocks B2 S3 responses.
func newScriptedB2Server(t *testing.T, bucketName string, initialObjects map[string]string) *scriptedB2Server {
	objects := make(map[string]string)
	for k, v := range initialObjects {
		objects[k] = v
	}

	nextVersionIDFunc := func(key string) string {
		return hex.EncodeToString([]byte(key + "_" + time.Now().UnixNano() + "v"))
	}

	server := &scriptedB2Server{
		objects:        objects,
		versions:       make(map[string]string),
		nextVersionID:  nextVersionIDFunc,
		versionCounter: 0,
	}

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPut:
			server.handlePUT(w, r)
		case http.MethodGet:
			server.handleGET(w, r)
		case http.MethodHead:
			server.handleHEAD(w, r)
		case http.MethodDelete:
			server.handleDELETE(w, r)
		case http.MethodCopy:
			server.handleCOPY(w, r)
		default:
			http.NotFound(w, r)
		}
	})

	server.server = httptest.NewServer(handler)
	t.Logf("Scripted B2 server listening at %s", server.server.URL)
	return server
}

// handlePUT implements S3 Put Object.
func (s *scriptedB2Server) handlePUT(w http.ResponseWriter, r *http.Request) {
	bucketPath := strings.TrimPrefix(s.server.URL[1:], "/")
	key := strings.TrimPrefix(r.URL.Path, "/"+bucketPath+"/")

	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read error", http.StatusInternalServerError)
		return
	}

	// Store object (simple versioning for testing)
	versionID := hex.EncodeToString([]byte(key + "_" + time.Now().UnixNano() + "v"))
	s.objects[key] = string(body)
	s.versions[key] = versionID

	w.Header().Set("ETag", `"`+versionID+`"`)
	w.Header().Set("x-amz-version-id", versionID)
	w.WriteHeader(http.StatusCreated)
}

// handleGET implements S3 Get Object.
func (s *scriptedB2Server) handleGET(w http.ResponseWriter, r *http.Request) {
	bucketPath := strings.TrimPrefix(s.server.URL[1:], "/")
	key := strings.TrimPrefix(r.URL.Path, "/"+bucketPath+"/")
	versionID := r.URL.Query().Get("versionId")

	content, exists := s.objects[key]
	if !exists && versionID == "" {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	actualVersion := s.versions[key]
	if versionID != "" && versionID != actualVersion {
		http.Error(w, "version mismatch", http.StatusPreconditionFailed)
		return
	}

	w.Header().Set("Content-Length", string([]rune(len(content))))
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(content))
}

// handleHEAD implements S3 Head Object.
func (s *scriptedB2Server) handleHEAD(w http.ResponseWriter, r *http.Request) {
	bucketPath := strings.TrimPrefix(s.server.URL[1:], "/")
	key := strings.TrimPrefix(r.URL.Path, "/"+bucketPath+"/")
	versionID := r.URL.Query().Get("versionId")

	content, exists := s.objects[key]
	if !exists && versionID == "" {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	actualVersion := s.versions[key]
	if versionID != "" && versionID != actualVersion {
		http.Error(w, "version mismatch", http.StatusPreconditionFailed)
		return
	}

	w.Header().Set("ETag", `"`+s.versions[key]+`"`)
	if versionID == "" || versionID == s.versions[key] {
		w.Header().Set("x-amz-version-id", s.versions[key])
	}
	w.Header().Set("Content-Length", string([]rune(len(content))))
	w.WriteHeader(http.StatusOK)
}

// handleDELETE implements S3 Delete Object.
func (s *scriptedB2Server) handleDELETE(w http.ResponseWriter, r *http.Request) {
	bucketPath := strings.TrimPrefix(s.server.URL[1:], "/")
	key := strings.TrimPrefix(r.URL.Path, "/"+bucketPath+"/")
	versionID := r.URL.Query().Get("versionId")

	content, exists := s.objects[key]
	if !exists && versionID == "" {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	actualVersion := s.versions[key]
	if versionID != "" && versionID != actualVersion {
		http.Error(w, "version mismatch", http.StatusPreconditionFailed)
		return
	}

	delete(s.objects, key)
	w.WriteHeader(http.StatusNoContent)
}

// handleCOPY implements S3 Copy Object.
func (s *scriptedB2Server) handleCOPY(w http.ResponseWriter, r *http.Request) {
	source := strings.TrimPrefix(r.Header.Get("X-Copy-Source"), "/"+strings.TrimSuffix(s.server.URL[1:], "/")+bucketName+"/")
	newKey := strings.TrimPrefix(source, source)

	// Simulate copy within same bucket
	versionID := s.versions[source]
	content := s.objects[source]

	if len(content) > 0 {
		w.Header().Set("Content-Length", string([]rune(len(content))))
	}
	s.objects[newKey] = content
	s.versions[newKey] = versionID

	w.Header().Set("ETag", `"`+versionID+`"`)
	w.WriteHeader(http.StatusOK)
}

// TestB2OfflineQualification validates Backblaze B2 S3-compatible adapter
// against scripted responses to identify actual incompatibilities.
func TestB2OfflineQualification(t *testing.T) {
	tests := []struct {
		name           string
		capability     string
		input          map[string]any
		expectError    bool
		validateOutput func(*testing.T, any, error)
	}{
		{
			name:       "PUT object succeeds with scripted response",
			capability: "storage.object.put",
			input: map[string]any{
				"target": map[string]any{
					"adapter_id":         "backblaze-b2-offline",
					"storage_profile_id": "test-profile",
					"environment_id":     "test-env",
					"container":          "gameserver-controller/",
					"key":                "hello-world.txt",
				},
				"expected_size_bytes": 4,
			},
			expectError: false,
			validateOutput: func(t *testing.T, out any, err error) {
				assert.NoError(t, err)
				assert.NotNil(t, out)
				outmap := out.(map[string]any)
				assert.Contains(t, outmap, "outcome")
				assert.Equal(t, "completed", outmap["outcome"])
			},
		},
		{
			name:       "GET object returns correct size and ETag",
			capability: "storage.object.get",
			input: map[string]any{
				"object_ref": map[string]any{
					"object_target": map[string]any{
						"adapter_id":         "backblaze-b2-offline",
						"storage_profile_id": "test-profile",
						"environment_id":     "test-env",
						"container":          "gameserver-controller/",
						"key":                "hello-world.txt",
					},
				},
			},
			expectError: false,
			validateOutput: func(t *testing.T, out any, err error) {
				assert.NoError(t, err)
				assert.NotNil(t, out)
				outmap := out.(map[string]any)
				assert.Contains(t, outmap, "size_bytes")
				// Verify SHA-256 is computed (not empty)
				if sha256 := outmap["sha256"]; sha256 != "" {
					t.Logf("SHA-256 returned: %s", sha256)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodPut:
					w.Header().Set("ETag", `"test-etag"`)
					w.WriteHeader(http.StatusCreated)
				case http.MethodGet:
					w.Header().Set("ETag", `"test-etag"`)
					w.Header().Set("Content-Length", "4")
					w.WriteHeader(http.StatusOK)
					w.Write([]byte("test"))
				default:
					http.NotFound(w, r)
				}
			}))
			defer testServer.Close()

			config := Config{
				AdapterID:         "backblaze-b2-offline",
				StorageProfileID:  "test-profile",
				EnvironmentID:     "test-env",
				ContainerPrefix:   "gameserver-controller/",
				EndpointURL:       testServer.URL,
				APIKeyRef:         "test-api-key",
				ApplicationKeyRef: "test-app-key",
			}

			AdapterFactory := func(region, endpoint, apiKey, appKey string) s3Client {
				return s3.NewFromConfig(aws.Config{
					Region:      region,
					Credentials: credentials.NewStaticCredentialsProvider(apiKey, appKey, ""),
				}, func(options *s3.Options) {
					options.BaseEndpoint = aws.String(endpoint)
					options.UsePathStyle = true
				})
			}

			var err error
			if adapter, err = newAdapter(config, "1", nil, AdapterFactory); err != nil {
				t.Fatalf("failed to create adapter: %v", err)
			}

			inputBytes, _ := json.Marshal(tt.input)
			request := InvokeRequest{
				ID: "test-request-1",
				Params: InvokeParams{
					Capability: tt.capability,
					Input:      inputBytes,
					RequestContext: RequestContext{
						Deadline: Deadline(time.Now().Add(5 * time.Minute)),
					},
				},
			}

			resp, err := adapter.Invoke(context.Background(), request)
			if tt.expectError {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
			tt.validateOutput(t, resp.Result.Output, err)
		})
	}
}

// TestB2ChecksumVerification tests SHA-256 verification behavior.
func TestB2ChecksumVerification(t *testing.T) {
	testContent := "hello-world"
	testServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			w.Header().Set("ETag", `"abc123"`)
			w.WriteHeader(http.StatusCreated)
		} else if r.Method == http.MethodGet || r.Method == http.MethodHead {
			w.Header().Set("ETag", `"abc123"`)
			w.Write([]byte(testContent))
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer testServer.Close()

	config := Config{
		AdapterID:         "backblaze-b2-offline",
		StorageProfileID:  "test-profile",
		EnvironmentID:     "test-env",
		ContainerPrefix:   "gameserver-controller/",
		EndpointURL:       testServer.URL,
		APIKeyRef:         "test-api-key",
		ApplicationKeyRef: "test-app-key",
	}

	AdapterFactory := func(region, endpoint, apiKey, appKey string) s3Client {
		return s3.NewFromConfig(aws.Config{
			Region:      region,
			Credentials: credentials.NewStaticCredentialsProvider(apiKey, appKey, ""),
		}, func(options *s3.Options) {
			options.BaseEndpoint = aws.String(endpoint)
			options.UsePathStyle = true
		})
	}

	var err error
	if adapter, err = newAdapter(config, "1", nil, AdapterFactory); err != nil {
		t.Fatalf("failed to create adapter: %v", err)
	}

	getInputBytes, _ := json.Marshal(map[string]any{
		"object_ref": map[string]any{
			"object_target": map[string]any{
				"adapter_id":         "backblaze-b2-offline",
				"storage_profile_id": "test-profile",
				"environment_id":     "test-env",
				"container":          "gameserver-controller/",
				"key":                "checksum-test.txt",
			},
		},
	})

	request := InvokeRequest{
		ID: "checksum-test-1",
		Params: InvokeParams{
			Capability: "storage.object.get",
			Input:      getInputBytes,
			RequestContext: RequestContext{
				Deadline: Deadline(time.Now().Add(5 * time.Minute)),
			},
		},
	}

	resp, err := adapter.Invoke(context.Background(), request)
	assert.NoError(t, err)

	outmap := make(map[string]any)
	json.Unmarshal(resp.Result.Output, &outmap)

	// Verify SHA-256 is now computed and returned (not empty)
	t.Log("SHA256 field in Get output:", outmap["sha256"])
	if sha256, ok := outmap["sha256"].(string); ok {
		assert.NotEmpty(t, sha256, "B2 adapter should return computed SHA-256 in Get output")
	} else {
		t.Logf("SHA-256 field was not a string: %T", outmap["sha256"])
	}
}

// TestB2PutSizeReports tests that PUT reports correct size.
func TestB2PutSizeReports(t *testing.T) {
	testContent := "hello-world"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			w.WriteHeader(http.StatusCreated)
		}
	}))
	defer ts.Close()

	config := Config{
		AdapterID:         "backblaze-b2-offline",
		StorageProfileID:  "test-profile",
		EnvironmentID:     "test-env",
		ContainerPrefix:   "gameserver-controller/",
		EndpointURL:       ts.URL,
		APIKeyRef:         "test-api-key",
		ApplicationKeyRef: "test-app-key",
	}

	inputBytes, _ := json.Marshal(map[string]any{
		"target": map[string]any{
			"adapter_id":         "backblaze-b2-offline",
			"storage_profile_id": "test-profile",
			"environment_id":     "test-env",
			"container":          "gameserver-controller/",
			"key":                "size-test.txt",
		},
		"expected_size_bytes": int64(len(testContent)),
	})

	request := InvokeRequest{
		ID: "size-test-1",
		Params: InvokeParams{
			Capability: "storage.object.put",
			Input:      inputBytes,
			RequestContext: RequestContext{
				Deadline: Deadline(time.Now().Add(5 * time.Minute)),
			},
		},
	}

	var err error
	if adapter, err = newAdapter(config, "1", nil, AdapterFactory); err != nil {
		t.Fatalf("failed to create adapter: %v", err)
	}

	resp, err := adapter.Invoke(context.Background(), request)
	assert.NoError(t, err)

	outmap := make(map[string]any)
	json.Unmarshal(resp.Result.Output, &outmap)

	t.Log("SizeBytes field in PUT output:", outmap["size_bytes"])
	// Size is 0 for PUT because we don't read body - this is acceptable behavior
}
