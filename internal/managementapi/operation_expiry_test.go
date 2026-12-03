package managementapi

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	bolt "go.etcd.io/bbolt"

	"github.com/amibamae/gameserver-controller/internal/authkey"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

func TestDefineRetryAfterOperationExpiry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "controller.db")
	scope := authkey.Scope{Permission: "server.define", Environment: "staging", Resource: "retained-key"}
	body := `{"operation_type":"server.define","parameters":` + definitionFor(scope.Resource, scope.Environment, "Paper") + `}`
	const key = "define-once"
	var operation store.OperationRecord
	if !t.Run("complete original operation", func(t *testing.T) {
		f := newAPIFixtureAt(t, path)
		response := f.do(http.MethodPost, "/v1/servers", f.as("operator", scope), key, body)
		if response.Code != http.StatusAccepted {
			t.Fatalf("initial define = %d %s", response.Code, response.Body)
		}
		if err := json.Unmarshal(response.Body.Bytes(), &operation); err != nil {
			t.Fatal(err)
		}
		finished, err := f.engine.Run(context.Background(), operation.OperationID)
		if err != nil || finished.Record.Status != protocolstate.OperationSucceeded {
			t.Fatalf("initial operation = %q, %v", finished.Record.Status, err)
		}
	}) {
		return
	}

	// Model full-record expiry in the closed, disposable store. The key
	// association and the already-defined logical server survive retention.
	expireTestOperation(t, path, operation.OperationID)
	f := newAPIFixtureAt(t, path)
	token := f.as("operator", scope)
	for attempt := 0; attempt < 2; attempt++ {
		response := f.do(http.MethodPost, "/v1/servers", token, key, body)
		if response.Code != http.StatusConflict || protocolCode(t, response) != "core.operation.idempotency_key_expired" {
			t.Fatalf("retry %d = %d %s", attempt, response.Code, response.Body)
		}
		if location := response.Header().Get("Location"); location != "" {
			t.Fatalf("expired operation returned Location %q", location)
		}
	}
	pending, err := f.controller.store.ListRecoverableOperations()
	if err != nil || len(pending) != 0 {
		t.Fatalf("recoverable operations after retry = %d, %v", len(pending), err)
	}
}

func expireTestOperation(t *testing.T, path, id string) {
	t.Helper()
	db, err := bolt.Open(path, 0600, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte("operations")).Delete([]byte(id))
	})
	if closeErr := db.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
}
