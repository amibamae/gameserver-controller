package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// Requirement (protocol/conformance/requirements.md, Compatibility): unknown
// lifecycle or operation status values fail safely with
// core.compatibility.unknown_state; they never authorize a side effect.
// Vector: compatibility-response-evolution.json.
//
// The store tests show that reading such a record fails. These tests plant an
// unknown state in the real bbolt file, as a newer controller or a damaged
// file could leave it, and follow it to the boundary where it stops work:
//   - an unknown operation or step status stops the store from opening, so no
//     engine can run against it;
//   - an unknown logical-server lifecycle state stops Run and Advance before
//     any adapter call and before the operation leaves pending.
// In every case the record holding the unknown state is left as planted.

const unknownOperationStateOpenError = "verify operation recovery indexes: corrupt operation store: unknown protocol state: operation or step status"

const unknownLifecycleStateRunError = "load logical server before lifecycle projection: corrupt operation store: unknown protocol state: logical server lifecycle state"

// plantedUnknownState says which stored value gets an unknown state.
type plantedUnknownState struct {
	bucket string
	key    func(store.OperationRecord) []byte
	path   []string
	value  string
}

var (
	unknownOperationStatus = plantedUnknownState{bucket: "operations", key: operationKey, path: []string{"record", "status"}, value: "paused"}
	unknownStepStatus      = plantedUnknownState{bucket: "operations", key: operationKey, path: []string{"record", "steps", "0", "status"}, value: "paused"}
	unknownLifecycleState  = plantedUnknownState{bucket: "logical_servers", key: serverKey, path: []string{"record", "lifecycle_state"}, value: "hibernating"}
)

func operationKey(operation store.OperationRecord) []byte { return []byte(operation.OperationID) }

// serverKey matches the store's logical server key: the environment ID's
// length, a colon, the environment ID, then the server ID.
func serverKey(operation store.OperationRecord) []byte {
	environment := operation.Target.EnvironmentID
	return []byte(strconv.Itoa(len(environment)) + ":" + environment + operation.Target.ServerID)
}

func TestUnknownOperationStateStopsTheStoreFromOpening(t *testing.T) {
	for name, plant := range map[string]plantedUnknownState{"operation status": unknownOperationStatus, "step status": unknownStepStatus} {
		t.Run(name, func(t *testing.T) {
			fixture := newLifecycleEngineFixture(t)
			path, value := plantInClosedStore(t, fixture, plant)
			reopened, err := store.OpenBolt(path)
			if err == nil {
				_ = reopened.Close() // The test fails below either way; a close error adds nothing.
			}
			if !errors.Is(err, store.ErrUnknownState) || err.Error() != unknownOperationStateOpenError {
				t.Fatalf("open with an unknown %s: err = %v, want %q", name, err, unknownOperationStateOpenError)
			}
			requireUnchanged(t, path, plant, fixture.operation.Record, value)
		})
	}
}

func TestUnknownLifecycleStateNeverAuthorizesDispatch(t *testing.T) {
	for _, step := range []string{"Run", "Advance"} {
		t.Run(step, func(t *testing.T) {
			// The lifecycle fixture defines server-1 and its definition
			// projects the lifecycle before dispatch.
			fixture := newLifecycleEngineFixture(t)
			path, value := plantInClosedStore(t, fixture, unknownLifecycleState)
			reopened := openStore(t, path)
			engine, err := NewEngine(reopened, fixture.engine.adapters, fixture.engine.schemas, fixture.engine.definitions, fixture.authorizer, time.Minute, 3)
			if err != nil {
				t.Fatal(err)
			}
			advance := engine.Run
			if step == "Advance" {
				advance = engine.Advance
			}
			_, err = advance(context.Background(), fixture.operation.Record.OperationID)
			if !errors.Is(err, store.ErrUnknownState) || err.Error() != unknownLifecycleStateRunError {
				t.Fatalf("%s with an unknown lifecycle state: err = %v, want %q", step, err, unknownLifecycleStateRunError)
			}
			if calls := len(fixture.adapter.Calls()); calls != 0 {
				t.Fatalf("%s dispatched %d adapter calls despite an unknown lifecycle state", step, calls)
			}
			stored, err := reopened.GetOperation(fixture.operation.Record.OperationID)
			if err != nil {
				t.Fatal(err)
			}
			if stored.Record.Status != protocolstate.OperationPending || stored.Revision != fixture.operation.Revision {
				t.Fatalf("operation after %s = %s revision %d, want pending revision %d", step, stored.Record.Status, stored.Revision, fixture.operation.Revision)
			}
			closeStore(t, reopened)
			requireUnchanged(t, path, unknownLifecycleState, fixture.operation.Record, value)
		})
	}
}

// plantInClosedStore closes the fixture's store and writes the unknown state
// into its bbolt file. It returns the file and the exact bytes planted.
func plantInClosedStore(t *testing.T, fixture engineFixture, plant plantedUnknownState) (string, []byte) {
	t.Helper()
	path := fixtureDatabasePath(t)
	closeStore(t, fixture.store)
	return path, writeStoredValue(t, path, plant, fixture.operation.Record)
}

func openStore(t *testing.T, path string) *store.BoltStore {
	t.Helper()
	opened, err := store.OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	return opened
}

func closeStore(t *testing.T, opened *store.BoltStore) {
	t.Helper()
	if err := opened.Close(); err != nil {
		t.Fatalf("close the store: %v", err)
	}
}

func requireUnchanged(t *testing.T, path string, plant plantedUnknownState, operation store.OperationRecord, planted []byte) {
	t.Helper()
	if after := readStoredValue(t, path, plant, operation); !bytes.Equal(planted, after) {
		t.Fatalf("the record holding the unknown state was rewritten:\nplanted %s\nafter   %s", planted, after)
	}
}

// fixtureDatabasePath finds the fixture's database. The fixture creates it
// in the test's first temporary directory, a sibling of any later one.
func fixtureDatabasePath(t *testing.T) string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(filepath.Dir(t.TempDir()), "*", "controller.db"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("fixture databases = %v, %v; want exactly one", matches, err)
	}
	return matches[0]
}

func writeStoredValue(t *testing.T, path string, plant plantedUnknownState, operation store.OperationRecord) []byte {
	t.Helper()
	db := openRaw(t, path)
	defer closeRaw(t, db)
	var planted []byte
	err := db.Update(func(tx *bolt.Tx) error {
		bucket := tx.Bucket([]byte(plant.bucket))
		var stored map[string]any
		if err := json.Unmarshal(bucket.Get(plant.key(operation)), &stored); err != nil {
			return err
		}
		setPath(t, stored, plant.path, plant.value)
		encoded, err := json.Marshal(stored)
		if err != nil {
			return err
		}
		planted = encoded
		return bucket.Put(plant.key(operation), encoded)
	})
	if err != nil {
		t.Fatalf("plant %v=%q: %v", plant.path, plant.value, err)
	}
	return planted
}

func readStoredValue(t *testing.T, path string, plant plantedUnknownState, operation store.OperationRecord) []byte {
	t.Helper()
	db := openRaw(t, path)
	defer closeRaw(t, db)
	var value []byte
	if err := db.View(func(tx *bolt.Tx) error {
		value = append([]byte(nil), tx.Bucket([]byte(plant.bucket)).Get(plant.key(operation))...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(value) == 0 {
		t.Fatalf("no stored value in %s", plant.bucket)
	}
	return value
}

// openRaw opens the bbolt file directly. bbolt locks the file, so the store
// must not hold it at the same time; the tests read it only between engine
// calls.
func openRaw(t *testing.T, path string) *bolt.DB {
	t.Helper()
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	return db
}

func closeRaw(t *testing.T, db *bolt.DB) {
	t.Helper()
	if err := db.Close(); err != nil {
		t.Errorf("close raw database: %v", err)
	}
}

// setPath sets a value inside decoded JSON. Numeric path parts index arrays.
func setPath(t *testing.T, node any, path []string, value string) {
	t.Helper()
	for i, part := range path {
		last := i == len(path)-1
		switch current := node.(type) {
		case map[string]any:
			if last {
				current[part] = value
				return
			}
			node = current[part]
		case []any:
			index, err := strconv.Atoi(part)
			if err != nil || index >= len(current) {
				t.Fatalf("path %v: bad index %q", path, part)
			}
			node = current[index]
		default:
			t.Fatalf("path %v: %q is not inside an object or array", path, part)
		}
	}
}
