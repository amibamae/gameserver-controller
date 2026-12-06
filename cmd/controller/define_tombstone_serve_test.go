package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/amibamae/gameserver-controller/internal/config"
)

// L72: a retained idempotency key continues to block a repeated define
// after the terminal operation has expired and the controller restarts.
func TestRunningControllerRefusesExpiredDefineIdempotencyKey(t *testing.T) {
	value, configPath := servingConfig(t)
	databasePath := value.Controller.StateStore.Path
	secret := issueTestKey(t, databasePath).Secret

	operationID := completeDefineBeforeRetention(t, value, configPath, secret)
	removeExpiredDefineRecord(t, databasePath, operationID)
	before := defineRetentionState(t, databasePath)
	if len(before["idempotency"]) != 1 || len(before["logical_servers"]) != 1 {
		t.Fatal("retention fixture did not preserve the key and the defined server")
	}
	if len(before["operations"]) != 0 || len(before["resource_locks"]) != 0 {
		t.Fatal("retention fixture still contains an operation or a lock")
	}

	checkExpiredDefineAfterRestart(t, value, configPath, secret)
	if after := defineRetentionState(t, databasePath); !reflect.DeepEqual(before, after) {
		t.Fatal("refused define changed an operation, lock, idempotency entry or server")
	}
}

func completeDefineBeforeRetention(t *testing.T, value config.Config, path, secret string) string {
	t.Helper()
	client, base, stop := startDefineRetentionController(t, value, path)
	defer stop()
	getUntilReachable(t, client, base+"/v1/servers/server-1", secret)

	response, err := postReplayDefinition(t, client, base, secret, restartDefinition)
	if err != nil {
		t.Fatal(err)
	}
	closeReplayBody(t, response)
	location := response.Header.Get("Location")
	if response.StatusCode != http.StatusAccepted || !strings.HasPrefix(location, "/v1/operations/") {
		t.Fatalf("initial define = HTTP %d, Location %q, want an accepted operation", response.StatusCode, location)
	}
	return pollUntilSucceeded(t, client, base+location, secret).OperationID
}

func removeExpiredDefineRecord(t *testing.T, path, operationID string) {
	t.Helper()
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	// The controller retains terminal records. Model the post-retention
	// store in a closed disposable database by removing only the full record.
	err = db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte("operations")).Delete([]byte(operationID))
	})
	if closeErr := db.Close(); closeErr != nil {
		t.Error(closeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func defineRetentionState(t *testing.T, path string) map[string]map[string]string {
	t.Helper()
	state := make(map[string]map[string]string)
	for _, bucket := range []string{"idempotency", "logical_servers", "operations", "resource_locks"} {
		state[bucket] = storedBucket(t, path, bucket)
	}
	return state
}

func checkExpiredDefineAfterRestart(t *testing.T, value config.Config, path, secret string) {
	t.Helper()
	client, base, stop := startDefineRetentionController(t, value, path)
	defer stop()
	if status, body := getUntilReachable(t, client, base+"/v1/servers/server-1", secret); status != http.StatusOK {
		t.Fatalf("defined server after restart = HTTP %d %s", status, body)
	}
	for range 2 {
		checkExpiredDefineResponse(t, client, base, secret)
	}
}

func checkExpiredDefineResponse(t *testing.T, client *http.Client, base, secret string) {
	t.Helper()
	response, err := postReplayDefinition(t, client, base, secret, restartDefinition)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	closeReplayBody(t, response)
	if err != nil {
		t.Fatal(err)
	}
	const expired = "{\"type\":\"about:blank\",\"title\":\"Conflict\",\"status\":409,\"protocol_error\":{\"code\":\"core.operation.idempotency_key_expired\",\"category\":\"conflict\",\"message\":\"The Idempotency-Key was used for an operation that is no longer retained.\",\"retryable\":false}}\n"
	if response.StatusCode != http.StatusConflict || string(body) != expired {
		t.Fatalf("expired define = HTTP %d %s, want %s", response.StatusCode, body, expired)
	}
	if location := response.Header.Get("Location"); location != "" {
		t.Fatalf("expired define returned Location %q", location)
	}
}

func startDefineRetentionController(t *testing.T, value config.Config, path string) (*http.Client, string, func()) {
	t.Helper()
	if runtime.GOOS != "windows" {
		client, stop := startStoppable(t, value, path)
		return client, "https://" + value.Controller.ManagementAPI.ListenAddress, stop
	}
	// Production startup checks Unix key-file modes. Use fixture TLS with
	// the same runtime, management handler, keyring and runner on Windows.
	controller, handler := buildDefineReplayController(t, value, path)
	controller.StartRunner(context.Background(), nil)
	server := httptest.NewTLSServer(handler)
	client := server.Client()
	client.Timeout = 5 * time.Second
	return client, server.URL, func() {
		server.Close()
		if err := controller.Close(); err != nil {
			t.Errorf("close controller: %v", err)
		}
	}
}
