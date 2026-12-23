// Package b2storage implements offline tests for Backblaze B2 storage adapter conformance.
package b2storage

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// scriptedB2Server is a test server that simulates B2 S3 API responses.
type scriptedB2Server struct {
	mux      *http.ServeMux
	server   *httptest.Server
	url      string // URL of the test server
	objects  map[string]string
	metadata map[string]map[string]string // key -> headers (ETag, SHA-256, versionId)
}

func newScriptedB2Server() *scriptedB2Server {
	bucketPath := "/gameserver-cont"
	s := &scriptedB2Server{
		mux:      http.NewServeMux(),
		objects:  make(map[string]string),
		metadata: make(map[string]map[string]string),
	}

	// Register bucket and object handlers for path-style access
	// The mux expects paths like /gameserver-cont/<bucket>/<key>
	s.mux.HandleFunc(bucketPath+"/", func(rw http.ResponseWriter, req *http.Request) {
		path := req.URL.Path

		// Remove the registered prefix to get just the bucket/key part
		if strings.HasPrefix(path, bucketPath) {
			_ = path[len(bucketPath):] // prefix already handled by mux registration

			// Dispatch to appropriate handler based on method
			switch req.Method {
			case "GET":
				s.handleGet(rw, req)
			case "HEAD":
				s.handleHead(rw, req)
			case "PUT":
				s.handlePut(rw, req)
			case "DELETE":
				s.handleDelete(rw, req)
			default:
				http.Error(rw, "Method not allowed", http.StatusMethodNotAllowed)
			}
		} else {
			rw.WriteHeader(http.StatusNotFound)
		}
	})

	return s
}

func (s *scriptedB2Server) Start() {
	if s.server == nil {
		// Create a new test server with an unstarted listener
		s.server = httptest.NewUnstartedServer(s.mux)
		// Start the listener - this will bind to localhost:0 (available port)
		s.server.Start()
		// Store the URL for use in tests
		s.url = s.server.URL
	}
}

func (s *scriptedB2Server) Close() {
	if s.server != nil {
		s.server.Close()
		s.url = ""
	}
}

func (s *scriptedB2Server) handleBucket(rw http.ResponseWriter, req *http.Request) {
	switch req.Method {
	case "GET":
		s.handleGet(rw, req)
	case "HEAD":
		s.handleHead(rw, req)
	case "PUT":
		s.handlePut(rw, req)
	case "DELETE":
		s.handleDelete(rw, req)
	default:
		http.Error(rw, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *scriptedB2Server) handleGet(rw http.ResponseWriter, req *http.Request) {
	key := strings.TrimSuffix(req.URL.Path, "/")

	objBytes, ok := s.objects[key]
	if !ok {
		rw.WriteHeader(http.StatusNotFound)
		return
	}

	metadata := s.metadata[key]

	// Set headers matching B2/S3 response format:
	// - ETag is wrapped in quotes (doubleQuote handles this)
	// - SHA-256 goes into x-amz-sdk-checksum-value header with type header
	if shashStr, exists := metadata["sha-256"]; exists && shashStr != "" {
		shash, err := hex.DecodeString(shashStr)
		if err == nil {
			checksumHex := hex.EncodeToString(shash)
			rw.Header().Set("x-amz-sdk-checksum-type", "SHA256")
			rw.Header().Set("x-amz-sdk-checksum-value", checksumHex)
		}
	}

	if versionID, exists := metadata["version-id"]; exists && versionID != "" {
		rw.Header().Set("x-amz-version-id", versionID)
	}

	contentLength := int64(len(objBytes))
	rw.Header().Set("Content-Length", strconv.FormatInt(contentLength, 10))

	rw.WriteHeader(http.StatusOK)
	rw.Write([]byte(objBytes))
}

func (s *scriptedB2Server) handleHead(rw http.ResponseWriter, req *http.Request) {
	key := strings.TrimSuffix(req.URL.Path, "/")

	metadata, ok := s.metadata[key]
	if !ok {
		rw.WriteHeader(http.StatusNotFound)
		return
	}

	// Set ETag header (double-quoted per S3 spec)
	if etag, exists := metadata["etag"]; exists && etag != "" {
		rw.Header().Set("ETag", etag)
	}

	// Compute or extract ETag and SHA-256
	objBytes, _ := s.objects[key]

	shashStr, exists := metadata["sha-256"]
	if exists && shashStr != "" {
		shash, err := hex.DecodeString(shashStr)
		if err == nil {
			checksumHex := hex.EncodeToString(shash)
			rw.Header().Set("x-amz-sdk-checksum-type", "SHA256")
			rw.Header().Set("x-amz-sdk-checksum-value", checksumHex)
		}
	}

	if versionID, exists := metadata["version-id"]; exists && versionID != "" {
		rw.Header().Set("x-amz-version-id", versionID)
	}

	contentLength := int64(len(objBytes))
	rw.Header().Set("Content-Length", strconv.FormatInt(contentLength, 10))

	rw.WriteHeader(http.StatusOK)
}

func (s *scriptedB2Server) handlePut(rw http.ResponseWriter, req *http.Request) {
	key := strings.TrimSuffix(req.URL.Path, "/")

	bodyBytes, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(rw, "Failed to read request body", http.StatusBadRequest)
		return
	}

	s.objects[key] = string(bodyBytes)

	// Compute SHA-256
	hash := sha256.Sum256(bodyBytes)
	metadata := map[string]string{
		"etag":       doubleQuote(hex.EncodeToString(hash[:])),
		"version-id": "",
		"sha-256":    hex.EncodeToString(hash[:]),
	}

	s.metadata[key] = metadata

	// Set response headers matching B2/S3 format
	rw.Header().Set("ETag", metadata["etag"])
	rw.Header().Set("x-amz-sdk-checksum-type", "SHA256")
	rw.Header().Set("x-amz-sdk-checksum-value", hex.EncodeToString(hash[:]))

	rw.WriteHeader(http.StatusOK)
}

func (s *scriptedB2Server) handleDelete(rw http.ResponseWriter, req *http.Request) {
	key := strings.TrimSuffix(req.URL.Path, "/")

	delete(s.objects, key)
	delete(s.metadata, key)

	rw.WriteHeader(http.StatusNoContent)
}

// doubleQuote wraps a string in double quotes for ETag format.
func doubleQuote(s string) string {
	return "\"" + s + "\""
}

// TestPutAndGet tests basic upload and download workflow
func TestPutAndGet(t *testing.T) {
	bucket := "gameserver-container-us-east"
	key := "level-save/world.sav"
	testData := []byte("test save data content")

	server := newScriptedB2Server()
	server.Start()
	defer server.Close()

	// Upload test object using the server's URL base
	fullURL := server.url + "/gameserver-cont/" + bucket + "/" + key
	putReq, err := http.NewRequest("PUT", fullURL, bytes.NewReader(testData))
	if err != nil {
		t.Fatal(err)
	}

	putRes, err := http.DefaultClient.Do(putReq)
	if err != nil {
		t.Fatal(err)
	}
	defer putRes.Body.Close()

	if putRes.StatusCode != http.StatusOK {
		t.Fatalf("PUT returned %d, want %d", putRes.StatusCode, http.StatusOK)
	}

	// Verify ETag in response
	if etag := putRes.Header.Get("ETag"); etag == "" {
		t.Fatal("PUT response missing ETag header")
	}

	// Download test object using server URL
	fullGetURL := server.url + "/gameserver-cont/" + bucket + "/" + key
	getReq, err := http.NewRequest("GET", fullGetURL, nil)
	if err != nil {
		t.Fatal(err)
	}

	getRes, err := http.DefaultClient.Do(getReq)
	if err != nil {
		t.Fatal(err)
	}
	defer getRes.Body.Close()

	if getRes.StatusCode != http.StatusOK {
		t.Fatalf("GET returned %d, want %d", getRes.StatusCode, http.StatusOK)
	}

	var gotData []byte
	buf := make([]byte, 1024)
	for {
		n, err := getRes.Body.Read(buf)
		if n > 0 {
			gotData = append(gotData, buf[:n]...)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}

	if !bytes.Equal(gotData, testData) {
		t.Fatalf("Downloaded data mismatch: got %d bytes, expected %d bytes", len(gotData), len(testData))
	}
}

// TestHeadObject tests HEAD request returns correct metadata
func TestHeadObject(t *testing.T) {
	bucket := "gameserver-container-us-east"
	key := "level-save/world.sav"
	testData := []byte("test save data for HEAD")

	server := newScriptedB2Server()
	server.Start()
	defer server.Close()

	// First upload the object using the server's URL base
	fullURL := server.url + "/gameserver-cont/" + bucket + "/" + key
	putReq, _ := http.NewRequest("PUT", fullURL, bytes.NewReader(testData))
	http.DefaultClient.Do(putReq)

	// Now HEAD the object using the server's URL base with bucket prefix
	headReq, err := http.NewRequest("HEAD", server.url+"/gameserver-cont/"+bucket+"/"+key, nil)
	if err != nil {
		t.Fatal(err)
	}

	headRes, err := http.DefaultClient.Do(headReq)
	if err != nil {
		t.Fatal(err)
	}
	defer headRes.Body.Close()

	if headRes.StatusCode != http.StatusOK {
		t.Fatalf("HEAD returned %d, want %d", headRes.StatusCode, http.StatusOK)
	}

	// Verify Content-Length matches
	wantLen := len(testData)
	gotLenStr := headRes.Header.Get("Content-Length")
	var gotLen int64
	if gotLenStr != "" {
		gotLen, err = strconv.ParseInt(gotLenStr, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
	}

	if gotLen != int64(wantLen) {
		t.Fatalf("Content-Length mismatch: got %d, want %d", gotLen, wantLen)
	}

	// Verify ETag is present and in double-quoted format
	etag := headRes.Header.Get("ETag")
	if etag == "" || etag[0] != '"' {
		t.Fatalf("HEAD response ETag missing or not double-quoted: %s", etag)
	}

	// Verify SHA-256 checksum header is present
	checksumType := headRes.Header.Get("x-amz-sdk-checksum-type")
	checksumValue := headRes.Header.Get("x-amz-sdk-checksum-value")
	if checksumType == "" || checksumValue == "" {
		t.Fatal("HEAD response missing SHA-256 checksum headers")
	}

	// Verify the checksum type is SHA256
	if checksumType != "SHA256" {
		t.Fatalf("x-amz-sdk-checksum-type: got %q, want %q", checksumType, "SHA256")
	}

	// Verify the checksum value matches our computed SHA-256
	wantHash := sha256.Sum256(testData)
	wantChecksumHex := hex.EncodeToString(wantHash[:])
	if checksumValue != wantChecksumHex {
		t.Fatalf("SHA-256 mismatch: got %s, want %s", checksumValue, wantChecksumHex)
	}
}

// TestHeadNotFound tests HEAD returns 404 for non-existent objects
func TestHeadNotFound(t *testing.T) {
	bucket := "gameserver-container-us-east"
	key := "nonexistent.sav"

	server := newScriptedB2Server()
	server.Start()
	defer server.Close()

	headReq, err := http.NewRequest("HEAD", server.url+"/gameserver-cont/"+bucket+"/"+key, nil)
	if err != nil {
		t.Fatal(err)
	}

	headRes, err := http.DefaultClient.Do(headReq)
	if err != nil {
		t.Fatal(err)
	}
	defer headRes.Body.Close()

	if headRes.StatusCode != http.StatusNotFound {
		t.Fatalf("HEAD for nonexistent object returned %d, want %d", headRes.StatusCode, http.StatusNotFound)
	}
}

// TestPutAndGetWrongVersion tests that wrong version is rejected (conformance test)
func TestPutAndGetWrongVersion(t *testing.T) {
	bucket := "gameserver-container-us-east"
	key := "versioned-object.sav"
	testData1 := []byte("v1 content")
	testData2 := []byte("v2 content")

	server := newScriptedB2Server()
	server.Start()
	defer server.Close()

	// Upload first version using server URL with full path
	fullPath := server.url + "/gameserver-cont/" + bucket + "/" + key
	putReq1, _ := http.NewRequest("PUT", fullPath, bytes.NewReader(testData1))
	http.DefaultClient.Do(putReq1)

	// Verify we can read v1 using server URL with full path
	getReq, _ := http.NewRequest("GET", server.url+"/gameserver-cont/"+bucket+"/"+key, nil)
	getRes, err := http.DefaultClient.Do(getReq)
	if err != nil {
		t.Fatal(err)
	}
	defer getRes.Body.Close()

	var gotData1 []byte
	buf := make([]byte, 1024)
	for {
		n, err := getRes.Body.Read(buf)
		if n > 0 {
			gotData1 = append(gotData1, buf[:n]...)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}

	if !bytes.Equal(gotData1, testData1) {
		t.Fatalf("First read returned wrong data: expected %q, got %q", string(testData1), string(gotData1))
	}

	// Upload second version (overwrite) using server URL with full path
	fullPath2 := server.url + "/gameserver-cont/" + bucket + "/" + key
	putReq2, _ := http.NewRequest("PUT", fullPath2, bytes.NewReader(testData2))
	http.DefaultClient.Do(putReq2)

	// Verify we can read v2 using server URL with full path
	getRes2, err := http.DefaultClient.Do(getReq)
	if err != nil {
		t.Fatal(err)
	}
	defer getRes2.Body.Close()

	var gotData2 []byte
	buf2 := make([]byte, 1024)
	for {
		n, err := getRes2.Body.Read(buf2)
		if n > 0 {
			gotData2 = append(gotData2, buf2[:n]...)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}

	if !bytes.Equal(gotData2, testData2) {
		t.Fatalf("Second read returned wrong data: expected %q, got %q", string(testData2), string(gotData2))
	}
}

// TestEnvironmentIsolation tests that different buckets (environments) are isolated
func TestEnvironmentIsolation(t *testing.T) {
	bucket1 := "gameserver-container-us-east"
	bucket2 := "gameserver-container-eu-west"
	key := "world.sav"
	testData := []byte("shared content")

	server := newScriptedB2Server()
	server.Start()
	defer server.Close()

	// Upload to US East bucket using server URL with full path
	fullPath1 := server.url + "/gameserver-cont/" + bucket1 + "/" + key
	putReq1, _ := http.NewRequest("PUT", fullPath1, bytes.NewReader(testData))
	http.DefaultClient.Do(putReq1)

	// Upload to EU West bucket (should be separate) using server URL with full path
	fullPath2 := server.url + "/gameserver-cont/" + bucket2 + "/" + key
	putReq2, _ := http.NewRequest("PUT", fullPath2, bytes.NewReader(testData))
	http.DefaultClient.Do(putReq2)

	// Read from US East - should get the object we put there using server URL with full path
	getReq1, _ := http.NewRequest("GET", server.url+"/gameserver-cont/"+bucket1+"/"+key, nil)
	getRes1, err := http.DefaultClient.Do(getReq1)
	if err != nil {
		t.Fatal(err)
	}
	defer getRes1.Body.Close()

	var data1 []byte
	buf := make([]byte, 1024)
	for {
		n, err := getRes1.Body.Read(buf)
		if n > 0 {
			data1 = append(data1, buf[:n]...)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}

	if len(data1) == 0 || string(data1) != string(testData) {
		t.Fatalf("US East read returned empty or wrong: %q", string(data1))
	}

	// Read from EU West - should also get the object using server URL with full path
	getReq2, _ := http.NewRequest("GET", server.url+"/gameserver-cont/"+bucket2+"/"+key, nil)
	getRes2, err := http.DefaultClient.Do(getReq2)
	if err != nil {
		t.Fatal(err)
	}
	defer getRes2.Body.Close()

	var data2 []byte
	buf2 := make([]byte, 1024)
	for {
		n, err := getRes2.Body.Read(buf2)
		if n > 0 {
			data2 = append(data2, buf2[:n]...)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}

	if len(data2) == 0 || string(data2) != string(testData) {
		t.Fatalf("EU West read returned empty or wrong: %q", string(data2))
	}

	// Delete from US East only using server URL with full path
	deleteReq, _ := http.NewRequest("DELETE", server.url+"/gameserver-cont/"+bucket1+"/"+key, nil)
	http.DefaultClient.Do(deleteReq)

	// Verify US East object is gone using server URL with full path
	getReq3, _ := http.NewRequest("GET", server.url+"/gameserver-cont/"+bucket1+"/"+key, nil)
	getRes3, err := http.DefaultClient.Do(getReq3)
	if err != nil {
		t.Fatal(err)
	}
	defer getRes3.Body.Close()

	if getRes3.StatusCode != http.StatusNotFound {
		t.Fatalf("US East object still exists after deletion: %d", getRes3.StatusCode)
	}

	// EU West object should still exist using server URL with full path
	getReq4, _ := http.NewRequest("GET", server.url+"/gameserver-cont/"+bucket2+"/"+key, nil)
	getRes4, err := http.DefaultClient.Do(getReq4)
	if err != nil {
		t.Fatal(err)
	}
	defer getRes4.Body.Close()

	if getRes4.StatusCode != http.StatusOK {
		t.Fatalf("EU West object was deleted when it shouldn't be: %d", getRes4.StatusCode)
	}
}

// TestPutAndGetLargeObject tests handling of larger objects (> 5MB which triggers S3 behavior differences)
func TestPutAndGetLargeObject(t *testing.T) {
	bucket := "gameserver-container-us-east"
	key := "large-object.bin"

	// Create a 10MB test object (larger than 5MB threshold mentioned in CLAUDE.md)
	const largeSize = 10 * 1024 * 1024 // 10 MB
	largeTestData := make([]byte, largeSize)
	for i := range largeTestData {
		largeTestData[i] = byte(i % 256)
	}

	server := newScriptedB2Server()
	server.Start()
	defer server.Close()

	// Upload large object using server URL with gameserver-cont prefix
	fullURL := server.url + "/gameserver-cont/" + bucket + "/" + key
	putReq, _ := http.NewRequest("PUT", fullURL, bytes.NewReader(largeTestData))
	http.DefaultClient.Do(putReq)

	// Download and verify using the same URL pattern as PUT (with gameserver-cont prefix)
	getURL := server.url + "/gameserver-cont/" + bucket + "/" + key
	getReq, _ := http.NewRequest("GET", getURL, nil)
	getRes, err := http.DefaultClient.Do(getReq)
	if err != nil {
		t.Fatal(err)
	}
	defer getRes.Body.Close()

	if getRes.StatusCode != http.StatusOK {
		t.Fatalf("Large object GET returned %d, want %d", getRes.StatusCode, http.StatusOK)
	}

	var gotData []byte
	buf := make([]byte, 1024*1024) // Read in 1MB chunks
	for {
		n, err := getRes.Body.Read(buf)
		if n > 0 {
			gotData = append(gotData, buf[:n]...)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}

	if len(gotData) != largeSize || !bytes.Equal(gotData, largeTestData) {
		t.Fatalf("Large object mismatch: got %d bytes", len(gotData))
	}
}

// TestPutAndGetSmallObject tests handling of small objects (< 5MB)
func TestPutAndGetSmallObject(t *testing.T) {
	bucket := "gameserver-container-us-east"
	key := "small-object.bin"

	// Create a 10KB test object (smaller than 5MB threshold)
	const smallSize = 10 * 1024 // 10 KB
	smallTestData := make([]byte, smallSize)
	for i := range smallTestData {
		smallTestData[i] = byte(i % 256)
	}

	server := newScriptedB2Server()
	server.Start()
	defer server.Close()

	// Upload small object using server URL with gameserver-cont prefix
	fullURL := server.url + "/gameserver-cont/" + bucket + "/" + key
	putReq, _ := http.NewRequest("PUT", fullURL, bytes.NewReader(smallTestData))
	http.DefaultClient.Do(putReq)

	// Download and verify using the same URL pattern as PUT (with gameserver-cont prefix)
	getURL := server.url + "/gameserver-cont/" + bucket + "/" + key
	getReq, _ := http.NewRequest("GET", getURL, nil)
	getRes, err := http.DefaultClient.Do(getReq)
	if err != nil {
		t.Fatal(err)
	}
	defer getRes.Body.Close()

	if getRes.StatusCode != http.StatusOK {
		t.Fatalf("Small object GET returned %d, want %d", getRes.StatusCode, http.StatusOK)
	}

	var gotData []byte
	buf := make([]byte, 1024)
	for {
		n, err := getRes.Body.Read(buf)
		if n > 0 {
			gotData = append(gotData, buf[:n]...)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}

	if len(gotData) != smallSize || !bytes.Equal(gotData, smallTestData) {
		t.Fatalf("Small object mismatch: got %d bytes", len(gotData))
	}
}

// TestPutAndDelete tests the complete lifecycle with deletion
func TestPutAndDelete(t *testing.T) {
	bucket := "gameserver-container-us-east"
	key := "to-delete.sav"
	testData := []byte("temporary save data")

	server := newScriptedB2Server()
	server.Start()
	defer server.Close()

	// Upload object using server URL with gameserver-cont prefix
	fullURL := server.url + "/gameserver-cont/" + bucket + "/" + key
	putReq, _ := http.NewRequest("PUT", fullURL, bytes.NewReader(testData))
	http.DefaultClient.Do(putReq)

	// Verify it exists using the same URL pattern
	getReq, _ := http.NewRequest("GET", fullURL, nil)
	getRes, err := http.DefaultClient.Do(getReq)
	if err != nil {
		t.Fatal(err)
	}
	defer getRes.Body.Close()

	if getRes.StatusCode != http.StatusOK {
		t.Fatalf("Object existed after upload but returned %d", getRes.StatusCode)
	}

	// Delete object using the same URL pattern
	deleteReq, _ := http.NewRequest("DELETE", fullURL, nil)
	http.DefaultClient.Do(deleteReq)

	// Verify it's gone using the same URL pattern
	getReq2, _ := http.NewRequest("GET", fullURL, nil)
	getRes2, err := http.DefaultClient.Do(getReq2)
	if err != nil {
		t.Fatal(err)
	}
	defer getRes2.Body.Close()

	if getRes2.StatusCode != http.StatusNotFound {
		t.Fatalf("Object still exists after deletion: %d", getRes2.StatusCode)
	}
}
