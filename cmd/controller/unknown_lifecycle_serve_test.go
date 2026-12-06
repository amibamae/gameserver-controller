package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/config"

	bolt "go.etcd.io/bbolt"
)

// Requirement L55: an unknown lifecycle state fails with
// core.compatibility.unknown_state and causes no side effect. This defines
// server-1 through a running controller, stops it, rewrites the server's
// stored lifecycle state to a value the protocol does not define, and starts
// the controller again the normal way.
const (
	plantedUnknownLifecycle = "hibernating"
	server1Key              = "7:stagingserver-1" // store.logicalServerKey("staging", "server-1")
	unknownStateProblem     = `{"type":"about:blank","title":"Internal Server Error","status":500,"protocol_error":{"code":"core.compatibility.unknown_state","category":"compatibility_failure","message":"A stored server or operation has a state this controller does not recognize.","retryable":false}}`
)

// startStoppable starts the controller and returns a client and a function
// that stops it and waits for a clean shutdown, so the test can read the
// store file afterwards.
func startStoppable(t *testing.T, value config.Config, configPath string) (*http.Client, func()) {
	t.Helper()
	return startStoppableWithLog(t, value, configPath, io.Discard)
}

// startStoppableWithLog is startStoppable with the controller's log written
// to out.
func startStoppableWithLog(t *testing.T, value config.Config, configPath string, out io.Writer) (*http.Client, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serveTestHTTPS(ctx, value, configPath, out) }()
	client := testHTTPSClient(t, value.Controller.ManagementAPI.TLSCertificate)
	stop := func() {
		t.Helper()
		client.CloseIdleConnections()
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("controller shutdown: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("controller did not shut down")
		}
	}
	return client, stop
}

// plantUnknownLifecycleState rewrites server-1's stored lifecycle state and
// returns the stored bytes after the change.
func plantUnknownLifecycleState(t *testing.T, databasePath string) []byte {
	t.Helper()
	db, err := bolt.Open(databasePath, 0o600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	var planted []byte
	err = db.Update(func(tx *bolt.Tx) error {
		bucket := tx.Bucket([]byte("logical_servers"))
		var stored map[string]json.RawMessage
		if err := json.Unmarshal(bucket.Get([]byte(server1Key)), &stored); err != nil {
			return err
		}
		var record map[string]json.RawMessage
		if err := json.Unmarshal(stored["record"], &record); err != nil {
			return err
		}
		record["lifecycle_state"] = json.RawMessage(`"` + plantedUnknownLifecycle + `"`)
		encodedRecord, err := json.Marshal(record)
		if err != nil {
			return err
		}
		stored["record"] = encodedRecord
		if planted, err = json.Marshal(stored); err != nil {
			return err
		}
		return bucket.Put([]byte(server1Key), planted)
	})
	if closeErr := db.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	return planted
}

// storedBucket returns every key and value in one bucket of the closed store.
func storedBucket(t *testing.T, databasePath, bucket string) map[string]string {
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
	values := map[string]string{}
	if err := db.View(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte(bucket)).ForEach(func(key, value []byte) error {
			values[string(key)] = string(value)
			return nil
		})
	}); err != nil {
		t.Fatal(err)
	}
	return values
}

// The submit route reads the stored server before it looks at the request,
// so a lifecycle submission meets the unknown state before anything is
// planned or stored.
const unknownStateSubmission = `{"operation_type":"server.start","parameters":{"server_id":"server-1","environment_id":"staging"}}`

func TestRunningControllerReportsAnUnknownStoredLifecycleState(t *testing.T) {
	value, configPath := servingConfig(t)
	path := value.Controller.StateStore.Path
	key := issueTestKey(t, path)
	location := acceptWithoutRunning(t, value, configPath, key.Secret)
	base := "https://" + value.Controller.ManagementAPI.ListenAddress

	client, stop := startStoppable(t, value, configPath)
	pollUntilSucceeded(t, client, base+location, key.Secret)
	stop()
	planted := plantUnknownLifecycleState(t, path)
	operations, idempotency := storedBucket(t, path, "operations"), storedBucket(t, path, "idempotency")

	client, stop = startStoppable(t, value, configPath)
	status, body := getUntilReachable(t, client, base+"/v1/servers/server-1", key.Secret)
	submitStatus, submitBody := submitServerAction(t, client, base+"/v1/servers/server-1/operations", key.Secret, unknownStateSubmission)
	stop()
	assertUnknownStateProblem(t, "GET server-1", status, body)
	assertUnknownStateProblem(t, "submit server.start", submitStatus, submitBody)
	if after := storedBucket(t, path, "logical_servers")[server1Key]; after != string(planted) {
		t.Fatalf("stored server changed after the restart:\n got %s\nwant %s", after, planted)
	}
	if after := storedBucket(t, path, "operations"); !reflect.DeepEqual(after, operations) {
		t.Fatalf("the refused submission changed stored operations: before %d, after %d", len(operations), len(after))
	}
	if after := storedBucket(t, path, "idempotency"); !reflect.DeepEqual(after, idempotency) {
		t.Fatalf("the refused submission recorded an idempotency key: before %d, after %d", len(idempotency), len(after))
	}
}

func assertUnknownStateProblem(t *testing.T, request string, status int, body string) {
	t.Helper()
	if status != http.StatusInternalServerError || strings.TrimSpace(body) != unknownStateProblem {
		t.Fatalf("%s with an unknown stored lifecycle state = %d %s, want 500 %s", request, status, body, unknownStateProblem)
	}
	if strings.Contains(body, plantedUnknownLifecycle) {
		t.Fatalf("%s problem leaks the stored state: %s", request, body)
	}
}

// submitServerAction posts a lifecycle operation request with a fresh
// Idempotency-Key and returns the status and body.
func submitServerAction(t *testing.T, client *http.Client, url, secret, body string) (int, string) {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+secret)
	request.Header.Set("Idempotency-Key", "unknown-state-start-1")
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(data)
}

// getUntilReachable retries until the restarted listener answers.
func getUntilReachable(t *testing.T, client *http.Client, url, secret string) (int, string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		status, body := get(t, client, url, secret)
		if status != 0 {
			return status, body
		}
		if time.Now().After(deadline) {
			t.Fatalf("restarted controller never answered %s", url)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
