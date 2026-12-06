package main

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

// Requirement L151: the bearer token is accepted only in the Authorization
// header over TLS. This sends a valid key in that header, but over plain
// HTTP, to the running controller's HTTPS listener. The controller must not
// treat it as an authenticated request: it gets no operation, no secret in
// the reply, and nothing in the store.
func TestRunningControllerRefusesAValidKeyOverPlainHTTP(t *testing.T) {
	value, configPath := servingConfig(t)
	key := issueTestKey(t, value.Controller.StateStore.Path)
	address := value.Controller.ManagementAPI.ListenAddress

	client, stop := startStoppable(t, value, configPath)
	getUntilReachable(t, client, "https://"+address+"/v1/servers/server-1", key.Secret)

	plain := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}
	request, err := http.NewRequest(http.MethodPost, "http://"+address+"/v1/servers", strings.NewReader(restartDefinition))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+key.Secret)
	request.Header.Set("Idempotency-Key", "define-over-plain-http")
	request.Header.Set("Content-Type", "application/json")
	requirePlainHTTPRefused(t, plain, request, key.Secret)

	if status, served := get(t, client, "https://"+address+"/v1/servers/server-1", key.Secret); status != http.StatusNotFound {
		t.Fatalf("server-1 after a plain HTTP define = %d %s, want 404", status, served)
	}
	stop()
	if count := storedOperationCount(t, value.Controller.StateStore.Path); count != 0 {
		t.Fatalf("stored operations after a plain HTTP define = %d, want 0", count)
	}
}

// requirePlainHTTPRefused accepts the two ways Go's TLS listener refuses a
// plain HTTP request: a 400 reply before it closes the connection, or a
// connection reset that cuts the reply short (seen on Windows). Either way
// the request must not be accepted and the reply must not echo the secret.
func requirePlainHTTPRefused(t *testing.T, client *http.Client, request *http.Request, secret string) {
	t.Helper()
	response, err := client.Do(request)
	if err != nil {
		return // refused at the transport
	}
	body, _ := io.ReadAll(response.Body) // a reset after the status line is also a refusal
	response.Body.Close()
	if response.StatusCode != http.StatusBadRequest || response.Header.Get("Location") != "" {
		t.Fatalf("define over plain HTTP = %d Location %q %s, want 400 with no operation", response.StatusCode, response.Header.Get("Location"), body)
	}
	if strings.Contains(string(body), secret) {
		t.Fatalf("plain HTTP reply echoes the bearer secret: %s", body)
	}
}

func storedOperationCount(t *testing.T, databasePath string) int {
	t.Helper()
	db, err := bolt.Open(databasePath, 0o600, &bolt.Options{Timeout: time.Second, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	count := 0
	if err := db.View(func(tx *bolt.Tx) error {
		count = tx.Bucket([]byte("operations")).Stats().KeyN
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return count
}
