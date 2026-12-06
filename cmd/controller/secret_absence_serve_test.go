package main

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// Requirement L151: the secret part of a management API key appears in no
// log, response or stored record. This issues a key, runs a define to
// completion through a normally started controller, offers the key in every
// position the controller must refuse, stops the controller, and then
// searches the controller log, net/http's error log, every response body and
// every byte of the store file for the key.
const unauthorizedProblem = `{"type":"about:blank","title":"Unauthorized","status":401}`

// lockedBuffer collects log output written by the controller's goroutines.
type lockedBuffer struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.String()
}

// captureStandardLog sends the standard logger, which net/http uses for
// server errors when no ErrorLog is set, to a buffer for the rest of the
// test.
func captureStandardLog(t *testing.T) *lockedBuffer {
	t.Helper()
	captured := &lockedBuffer{}
	previous := log.Writer()
	log.SetOutput(captured)
	t.Cleanup(func() { log.SetOutput(previous) })
	return captured
}

func TestRunningControllerKeepsTheKeySecretOutOfLogsResponsesAndStore(t *testing.T) {
	value, configPath := servingConfig(t)
	key := issueTestKey(t, value.Controller.StateStore.Path)
	secretPart := strings.TrimPrefix(key.Secret, "gsc1_"+key.ID+"_")
	if secretPart == key.Secret || secretPart == "" {
		t.Fatalf("issued key %q does not have the gsc1_<id>_<secret> form", key.ID)
	}
	location := acceptWithoutRunning(t, value, configPath, key.Secret)
	address := value.Controller.ManagementAPI.ListenAddress
	base := "https://" + address

	standardLog := captureStandardLog(t)
	controllerLog := &lockedBuffer{}
	client, stop := startStoppableWithLog(t, value, configPath, controllerLog)
	operation := pollUntilSucceeded(t, client, base+location, key.Secret)
	if operation.ActorID != "automation" {
		t.Fatalf("define actor = %q, want automation", operation.ActorID)
	}
	responses := &strings.Builder{}
	for name, request := range misplacedKeyRequests(t, base, key.Secret) {
		requireUnauthorized(t, client, name, request, responses)
	}
	plainDefine := plainHTTPDefine(t, address, key.Secret)
	requirePlainHTTPRefused(t, &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}, plainDefine, key.Secret)
	stop()

	stored, err := os.ReadFile(value.Controller.StateStore.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(stored, []byte(key.ID)) || !strings.Contains(controllerLog.String(), "operation run finished") {
		t.Fatalf("the store does not hold key %s or the controller log is empty: %s", key.ID, controllerLog.String())
	}
	places := map[string]string{
		"controller log": controllerLog.String(), "net/http error log": standardLog.String(),
		"responses": responses.String(), "store file": string(stored),
	}
	for place, text := range places {
		if strings.Contains(text, secretPart) {
			t.Errorf("the %s contains the key secret", place)
		}
	}
}

// misplacedKeyRequests offers a valid key everywhere except the one place the
// controller accepts it: an Authorization header with the Bearer scheme.
func misplacedKeyRequests(t *testing.T, base, secret string) map[string]*http.Request {
	t.Helper()
	server := base + "/v1/servers/server-1"
	requests := map[string]*http.Request{
		"query parameter": newTestRequest(t, http.MethodGet, server+"?access_token="+secret, ""),
		"cookie":          newTestRequest(t, http.MethodGet, server, ""),
		"X-Api-Key":       newTestRequest(t, http.MethodGet, server, ""),
		"Token scheme":    newTestRequest(t, http.MethodGet, server, ""),
		"request body": newTestRequest(t, http.MethodPost, base+"/v1/servers",
			strings.Replace(restartDefinition, `{"operation_type"`, `{"access_token":"`+secret+`","operation_type"`, 1)),
	}
	requests["cookie"].AddCookie(&http.Cookie{Name: "access_token", Value: secret})
	requests["X-Api-Key"].Header.Set("X-Api-Key", secret)
	requests["Token scheme"].Header.Set("Authorization", "Token "+secret)
	requests["request body"].Header.Set("Idempotency-Key", "define-with-key-in-body")
	requests["request body"].Header.Set("Content-Type", "application/json")
	return requests
}

func newTestRequest(t *testing.T, method, url, body string) *http.Request {
	t.Helper()
	request, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return request
}

// requireUnauthorized sends one request whose key the controller must not
// accept, requires the exact 401 problem, and keeps the body for the final
// search.
func requireUnauthorized(t *testing.T, client *http.Client, name string, request *http.Request, responses *strings.Builder) {
	t.Helper()
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("%s: read the reply: %v", name, err)
	}
	responses.Write(body)
	if response.StatusCode != http.StatusUnauthorized || strings.TrimSpace(string(body)) != unauthorizedProblem {
		t.Fatalf("key in the %s = %d %s, want 401 %s", name, response.StatusCode, body, unauthorizedProblem)
	}
}

func plainHTTPDefine(t *testing.T, address, secret string) *http.Request {
	t.Helper()
	request := newTestRequest(t, http.MethodPost, "http://"+address+"/v1/servers", restartDefinition)
	request.Header.Set("Authorization", "Bearer "+secret)
	request.Header.Set("Idempotency-Key", "define-over-plain-http")
	request.Header.Set("Content-Type", "application/json")
	return request
}
