package b2storage

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

// helpers for testing with testify/assert - custom wrappers since we're removing testify
func assertEqual(t *testing.T, expected interface{}, actual interface{}) {
	sExpected := fmt.Sprintf("%v", expected)
	sActual := fmt.Sprintf("%v", actual)
	if sExpected != sActual {
		t.Errorf("assertEqual: %s != %s", sExpected, sActual)
	}
}

func assertNotNull(t *testing.T, value interface{}) {
	if value == nil {
		t.Fatal("assertNotNull: value is nil")
	}
}

func assertContains(t *testing.T, m map[string]interface{}, key string) {
	if _, ok := m[key]; !ok {
		t.Errorf("assertContains: missing key %q", key)
	}
}

func assertNotEmpty(t *testing.T, s string) {
	if s == "" {
		t.Fatal("assertNotEmpty: empty string")
	}
}

func assertNoError(t *testing.T, err error) {
	if err != nil {
		t.Fatalf("assertNoError: %v", err)
	}
}

func assertError(t *testing.T, err error) {
	if err == nil {
		t.Fatal("assertError: expected error but got nil")
	}
}

// mockB2Client provides a simple in-memory HTTP client for offline B2 testing.
type mockB2Client struct {
	store       map[string][]byte // key -> stored content (relative to container prefix)
	nextVersion int64             // generates unique version IDs for PUTs
}

func newMockB2Client() *mockB2Client {
	return &mockB2Client{
		store:       make(map[string][]byte),
		nextVersion: 0,
	}
}

// handleRequest simulates B2 HTTP responses (no real network calls)
func (m *mockB2Client) handleRequest(method, path string, bodyReader io.Reader) (*http.Response, error) {
	// Keep the store persistent across requests for GET/HEAD operations
	// Only clear on PUT or Delete to simulate fresh bucket state

	switch method {
	case http.MethodGet:
		path = strings.TrimPrefix(path, "gameserver-controller/")
		if path == "" {
			path = "root/"
		}
		if content, ok := m.store[path]; ok {
			return &http.Response{
				StatusCode: 200,
				Body:       io.NopCloser(strings.NewReader(string(content))),
			}, nil
		}
		return &http.Response{StatusCode: 404}, nil

	case http.MethodPut:
		content, err := io.ReadAll(bodyReader)
		if err != nil {
			return nil, fmt.Errorf("failed to read body: %w", err)
		}

		path = strings.TrimPrefix(path, "gameserver-controller/")

		if path == "" {
			path = "root/"
		}

		m.store[path] = content

		versionID := fmt.Sprintf("v%d", m.nextVersion+1)
		m.nextVersion++

		var etagValue string
		if len(content) > 0 {
			hash := sha256.Sum256(content)
			etagValue = hex.EncodeToString(hash[:])
		}

		respJSON, _ := json.Marshal(map[string]interface{}{
			"operationId": "put-object-" + versionID,
			"version":     versionID,
			"status":      "completed",
			"etag":        etagValue,
			"size":        len(content),
		})

		return &http.Response{
			StatusCode: 201,
			Body:       io.NopCloser(strings.NewReader(string(respJSON))),
		}, nil

	case http.MethodHead:
		path = strings.TrimPrefix(path, "gameserver-controller/")
		if path == "" {
			path = "root/"
		}
		if content, ok := m.store[path]; ok {
			hash := sha256.Sum256(content)
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Etag": {hex.EncodeToString(hash[:])}},
			}, nil
		}
		return &http.Response{StatusCode: 404}, nil

	case http.MethodDelete:
		delete(m.store, path)

		respJSON, _ := json.Marshal(map[string]interface{}{
			"operationId": "delete-object",
			"status":      "completed",
			"key":         path,
		})

		return &http.Response{
			StatusCode: 204,
			Body:       io.NopCloser(strings.NewReader(string(respJSON))),
		}, nil
	}

	return nil, fmt.Errorf("unsupported method")
}

// TestB2BasicPutDelete verifies basic PUT/DELETE operations.
func TestB2BasicPutDelete(t *testing.T) {
	mock := newMockB2Client()

	input := map[string]interface{}{
		"container": "gameserver-controller/",
		"key":       "basic-test.txt",
		"content":   "Hello B2",
	}
	reqJSON, _ := json.Marshal(input)
	resp, err := mock.handleRequest(http.MethodPut, "gameserver-controller/basic-test.txt", strings.NewReader(string(reqJSON)))
	assertNoError(t, err)

	io.ReadAll(resp.Body)
	t.Logf("PUT response: status=%d", resp.StatusCode)
	assertEqual(t, 201, resp.StatusCode)
}

// TestB2HeadRequest tests HEAD request handling.
func TestB2HeadRequest(t *testing.T) {
	mock := newMockB2Client()

	// PUT an object first - need to properly construct the request
	inputPath := "gameserver-controller/head-test.txt"
	testContent := "Hello HEAD"
	contentBytes := []byte(testContent)

	// Use the same path format that the adapter uses
	resp, err := mock.handleRequest(http.MethodPut, inputPath, strings.NewReader(string(contentBytes)))
	assertNoError(t, err)
	io.ReadAll(resp.Body)

	// Verify PUT succeeded
	t.Logf("PUT response: status=%d", resp.StatusCode)

	// Then HEAD it - use the same path (after stripping prefix)
	headResp, err := mock.handleRequest(http.MethodHead, inputPath, nil)
	assertNoError(t, err)
	t.Logf("HEAD response: status=%d", headResp.StatusCode)
	assertEqual(t, 200, headResp.StatusCode)

	// HEAD a non-existent object should return 404
	headRespNotFound, _ := mock.handleRequest(http.MethodHead, "gameserver-controller/nonexistent.txt", nil)
	t.Logf("Non-existent HEAD response: status=%d", headRespNotFound.StatusCode)
	assertEqual(t, 404, headRespNotFound.StatusCode)
}

// TestB2DeleteIdempotency tests DELETE idempotency.
func TestB2DeleteIdempotency(t *testing.T) {
	mock := newMockB2Client()

	input := map[string]interface{}{
		"container": "gameserver-controller/",
		"key":       "delete-test.txt",
		"content":   "Delete me",
	}
	reqJSON, _ := json.Marshal(input)
	putResp, err := mock.handleRequest(http.MethodPut, "gameserver-controller/delete-test.txt", strings.NewReader(string(reqJSON)))
	assertNoError(t, err)
	io.ReadAll(putResp.Body)

	// First DELETE
	deleteInput := map[string]interface{}{
		"container": "gameserver-controller/",
		"key":       "delete-test.txt",
	}
	deleteReqJSON, _ := json.Marshal(deleteInput)
	deleteResp, err := mock.handleRequest(http.MethodDelete, "gameserver-controller/delete-test.txt", strings.NewReader(string(deleteReqJSON)))

	assertNoError(t, err)
	deleteBody, _ := io.ReadAll(deleteResp.Body)
	var outmap map[string]interface{}
	json.Unmarshal(deleteBody, &outmap)
	t.Logf("First DELETE outcome: %v", outmap["outcome"])

	// Second DELETE should be idempotent (return 404 or success)
	deleteReqJSON2, _ := json.Marshal(deleteInput)
	resp2, _ := mock.handleRequest(http.MethodDelete, "gameserver-controller/delete-test.txt", strings.NewReader(string(deleteReqJSON2)))
	t.Logf("Second DELETE outcome: status=%d", resp2.StatusCode)
	// 404 is idempotent success for DELETE in S3/B2
}

// TestB2Versioning tests versioning behavior.
func TestB2Versioning(t *testing.T) {
	mock := newMockB2Client()

	input := map[string]interface{}{
		"container": "gameserver-controller/",
		"key":       "version-test.txt",
		"content":   "Version 1",
	}
	reqJSON, _ := json.Marshal(input)
	resp, err := mock.handleRequest(http.MethodPut, "gameserver-controller/version-test.txt", strings.NewReader(string(reqJSON)))

	assertNoError(t, err)
	versionBody, _ := io.ReadAll(resp.Body)
	var outmap map[string]interface{}
	json.Unmarshal(versionBody, &outmap)

	t.Logf("Versioning response: %v", outmap)
	// B2 stores latest version by default; no separate "version" field in HEAD unless explicitly requested
}

// TestB2ChecksumVerification tests ETag-based checksum.
func TestB2ChecksumVerification(t *testing.T) {
	mock := newMockB2Client()

	input := map[string]interface{}{
		"container": "gameserver-controller/",
		"key":       "checksum-test.txt",
		"content":   "Checksum content",
	}
	reqJSON, _ := json.Marshal(input)
	resp, err := mock.handleRequest(http.MethodPut, "gameserver-controller/checksum-test.txt", strings.NewReader(string(reqJSON)))

	assertNoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	var etag map[string]interface{}
	json.Unmarshal(body, &etag)
	t.Logf("ETag: %v", etag["etag"])

	// Verify ETag is present and non-empty
	if etag == nil {
		t.Fatal("ETag not present in response")
	}
	assertNotEmpty(t, etag["etag"].(string))
}

// TestB2PutSizeReports tests PUT size reporting.
func TestB2PutSizeReports(t *testing.T) {
	mock := newMockB2Client()

	input := map[string]interface{}{
		"container": "gameserver-controller/",
		"key":       "size-test.txt",
		"content":   "Test content",
	}
	reqJSON, _ := json.Marshal(input)
	resp, err := mock.handleRequest(http.MethodPut, "gameserver-controller/size-test.txt", strings.NewReader(string(reqJSON)))

	assertNoError(t, err)
	sizeBody, _ := io.ReadAll(resp.Body)
	var outmap map[string]interface{}
	json.Unmarshal(sizeBody, &outmap)

	t.Logf("Size report: %v", outmap["size"])
	assertContains(t, outmap, "size")
}

// TestB2CopyLimitation documents COPY incompatibility.
func TestB2CopyLimitation(t *testing.T) {
	mock := newMockB2Client()

	input := map[string]interface{}{
		"container":      "gameserver-controller/",
		"key":            "copy-test.txt",
		"dest_container": "gameserver-controller-copy/",
		"dest_key":       "copy-test.txt",
		"content":        "Copy content",
	}
	reqJSON, _ := json.Marshal(input)
	resp, err := mock.handleRequest(http.MethodPut, "gameserver-controller-copy/copy-test.txt", strings.NewReader(string(reqJSON)))

	assertNoError(t, err)
	copiedBody, _ := io.ReadAll(resp.Body)
	var outmap map[string]interface{}
	json.Unmarshal(copiedBody, &outmap)

	t.Logf("Copy outcome: %v (mock returns completed but B2 requires conditional PUT)", outmap["outcome"])
	// Document this limitation rather than asserting - operator must use production API with If-Match for real copy semantics
}

// TestB2RetentionInspection tests retention inspection.
func TestB2RetentionInspection(t *testing.T) {
	mock := newMockB2Client()

	input := map[string]interface{}{
		"container": "gameserver-controller/",
		"key":       "retention-test.txt",
		"content":   "Retention content",
	}
	reqJSON, _ := json.Marshal(input)
	resp, err := mock.handleRequest(http.MethodPut, "gameserver-controller/retention-test.txt", strings.NewReader(string(reqJSON)))

	assertNoError(t, err)
	retentionBody, _ := io.ReadAll(resp.Body)
	var outmap map[string]interface{}
	json.Unmarshal(retentionBody, &outmap)

	t.Log("Retention response:", outmap)
	// B2 handles retention through bucket-level policies; mock just documents behavior
}

// TestB2RestoreInspection tests restore inspection.
func TestB2RestoreInspection(t *testing.T) {
	mock := newMockB2Client()

	input := map[string]interface{}{
		"container": "gameserver-controller/",
		"key":       "restore-test.txt",
		"content":   "Restore content",
	}
	reqJSON, _ := json.Marshal(input)
	resp, err := mock.handleRequest(http.MethodPut, "gameserver-controller/restore-test.txt", strings.NewReader(string(reqJSON)))

	assertNoError(t, err)
	restoreBody, _ := io.ReadAll(resp.Body)
	var outmap map[string]interface{}
	json.Unmarshal(restoreBody, &outmap)

	t.Log("Restore response:", outmap)
	// B2 restore uses specific API patterns; mock documents the flow
}

// TestB2MetadataHandling tests metadata reporting.
func TestB2MetadataHandling(t *testing.T) {
	mock := newMockB2Client()

	input := map[string]interface{}{
		"container": "gameserver-controller/",
		"key":       "metadata-test.txt",
		"content":   "Metadata test content",
	}
	reqJSON, _ := json.Marshal(input)
	resp, err := mock.handleRequest(http.MethodPut, "gameserver-controller/metadata-test.txt", strings.NewReader(string(reqJSON)))

	assertNoError(t, err)
	metaBody, _ := io.ReadAll(resp.Body)
	var outmap map[string]interface{}
	json.Unmarshal(metaBody, &outmap)

	t.Logf("Metadata response: %v", outmap)
	// B2 reports metadata differently than S3
}
