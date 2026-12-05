package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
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
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serveTestHTTPS(ctx, value, configPath, io.Discard) }()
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

func storedServer1Bytes(t *testing.T, databasePath string) []byte {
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
	var value []byte
	if err := db.View(func(tx *bolt.Tx) error {
		value = append([]byte(nil), tx.Bucket([]byte("logical_servers")).Get([]byte(server1Key))...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestRunningControllerReportsAnUnknownStoredLifecycleState(t *testing.T) {
	value, configPath := servingConfig(t)
	key := issueTestKey(t, value.Controller.StateStore.Path)
	location := acceptWithoutRunning(t, value, configPath, key.Secret)
	base := "https://" + value.Controller.ManagementAPI.ListenAddress

	client, stop := startStoppable(t, value, configPath)
	pollUntilSucceeded(t, client, base+location, key.Secret)
	stop()
	planted := plantUnknownLifecycleState(t, value.Controller.StateStore.Path)

	client, stop = startStoppable(t, value, configPath)
	status, body := getUntilReachable(t, client, base+"/v1/servers/server-1", key.Secret)
	stop()
	if status != http.StatusInternalServerError || strings.TrimSpace(body) != unknownStateProblem {
		t.Fatalf("GET server-1 with an unknown stored lifecycle state = %d %s, want 500 %s", status, body, unknownStateProblem)
	}
	if strings.Contains(body, plantedUnknownLifecycle) {
		t.Fatalf("problem leaks the stored state: %s", body)
	}
	if after := storedServer1Bytes(t, value.Controller.StateStore.Path); !bytes.Equal(after, planted) {
		t.Fatalf("stored server changed after the restart:\n got %s\nwant %s", after, planted)
	}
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
