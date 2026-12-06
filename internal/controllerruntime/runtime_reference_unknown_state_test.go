package controllerruntime

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"

	bolt "go.etcd.io/bbolt"
)

// Requirement L55: an unknown stored lifecycle state fails with
// core.compatibility.unknown_state and authorizes no side effect. These
// tests run the real server.provision workflow, with its own lifecycle
// projection, in a normally built controller with scripted process adapters.
// Each one plants a lifecycle state the protocol does not define into the
// closed bbolt store and then builds the controller again.

const referencePlantedLifecycle = "hibernating"

// referenceStoreSnapshot is every key and value in every bucket of a closed
// store, so a test can show that a restart changed nothing at all.
type referenceStoreSnapshot map[string]map[string]string

func readReferenceStore(t *testing.T, directory string) referenceStoreSnapshot {
	t.Helper()
	snapshot := referenceStoreSnapshot{}
	withReferenceBolt(t, directory, true, func(tx *bolt.Tx) error {
		return tx.ForEach(func(name []byte, bucket *bolt.Bucket) error {
			values := map[string]string{}
			snapshot[string(name)] = values
			return bucket.ForEach(func(key, value []byte) error {
				values[string(key)] = string(value)
				return nil
			})
		})
	})
	return snapshot
}

// plantReferenceLifecycleState rewrites the reference server's stored
// lifecycle state, leaving every other field as it was.
func plantReferenceLifecycleState(t *testing.T, directory, state string) {
	t.Helper()
	key := []byte(strconv.Itoa(len(referenceEnvironment)) + ":" + referenceEnvironment + referenceServer)
	withReferenceBolt(t, directory, false, func(tx *bolt.Tx) error {
		bucket := tx.Bucket([]byte("logical_servers"))
		var stored map[string]json.RawMessage
		if err := json.Unmarshal(bucket.Get(key), &stored); err != nil {
			return err
		}
		record, err := withJSONMember(stored["record"], "lifecycle_state", strconv.Quote(state))
		if err != nil {
			return err
		}
		stored["record"] = record
		planted, err := json.Marshal(stored)
		if err != nil {
			return err
		}
		return bucket.Put(key, planted)
	})
}

func withJSONMember(object json.RawMessage, member, value string) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(object, &fields); err != nil {
		return nil, err
	}
	fields[member] = json.RawMessage(value)
	return json.Marshal(fields)
}

func withReferenceBolt(t *testing.T, directory string, readOnly bool, use func(*bolt.Tx) error) {
	t.Helper()
	db, err := bolt.Open(filepath.Join(directory, "state", "controller.db"), 0o600, &bolt.Options{Timeout: time.Second, ReadOnly: readOnly})
	if err != nil {
		t.Fatal(err)
	}
	if readOnly {
		err = db.View(use)
	} else {
		err = db.Update(use)
	}
	if closeErr := db.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
}

// A create was dispatched and the controller crashed before its outcome was
// recorded. With the server's lifecycle state now unknown, the controller
// refuses to start: recovery cannot mark the step outcome_unknown without
// projecting the server, so it sends nothing and writes nothing.
func TestReferenceRecoveryRefusesUnknownStoredLifecycleState(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	f, _, providerKey := prepareReferenceInterruptedCreate(t, ctx)
	plantReferenceLifecycleState(t, f.dir, referencePlantedLifecycle)
	before := readReferenceStore(t, f.dir)

	controller, err := f.build(t, f.load(t, f.configText(t, false)), f.credentials)
	if controller != nil {
		cleanupReferenceController(t, controller)
	}
	const want = "recover durable operations: load logical server before lifecycle projection: " +
		"corrupt operation store: unknown protocol state: logical server lifecycle state"
	if controller != nil || err == nil || err.Error() != want || !errors.Is(err, store.ErrUnknownState) {
		t.Fatalf("Build = %v, %v; want nil and %q wrapping store.ErrUnknownState", controller, err, want)
	}
	if after := readReferenceStore(t, f.dir); !reflect.DeepEqual(after, before) {
		t.Fatalf("refused startup changed the store:\nbefore %v\nafter  %v", before, after)
	}
	assertReferenceNoRestartDispatch(t, f.dir, providerKey)
}

// A provision was accepted but never dispatched. With the server's lifecycle
// state now unknown, the restarted controller's runner refuses to start the
// operation: it stays pending at the same revision and no adapter is called.
func TestReferenceRunnerRefusesUnknownStoredLifecycleState(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	f := prepareReferenceFixture(t)
	operationID := acceptReferenceProvisionWithoutRunning(t, ctx, f)
	plantReferenceLifecycleState(t, f.dir, referencePlantedLifecycle)
	before := readReferenceStore(t, f.dir)

	controller := f.open(t, false)
	runs := make(chan map[string]any, 16)
	controller.StartRunner(ctx, func(message string, fields map[string]any) {
		if message == "operation run finished" && fields["operation_id"] == operationID {
			select {
			case runs <- fields:
			default:
			}
		}
	})
	var run map[string]any
	select {
	case run = <-runs:
	case <-ctx.Done():
		t.Fatal("runner never reported a run of the accepted provision")
	}
	if err := controller.Close(); err != nil {
		t.Fatal(err)
	}
	// Engine.Run returns no record when it fails, so the log has no status; the
	// unchanged store below shows the operation is still pending.
	want := map[string]any{"operation_id": operationID, "status": "",
		"error": "load logical server before lifecycle projection: " +
			"corrupt operation store: unknown protocol state: logical server lifecycle state"}
	if !reflect.DeepEqual(run, want) {
		t.Fatalf("runner reported %v, want %v", run, want)
	}
	if after := readReferenceStore(t, f.dir); !reflect.DeepEqual(after, before) {
		t.Fatalf("refused run changed the store:\nbefore %v\nafter  %v", before, after)
	}
	for _, category := range []string{"hosting", "execution", "game"} {
		assertReferenceCalls(t, f.dir, category, []string{})
	}
}

// acceptReferenceProvisionWithoutRunning defines the reference server, then
// accepts server.provision in a controller whose runner never starts, and
// closes both controllers.
func acceptReferenceProvisionWithoutRunning(t *testing.T, ctx context.Context, f referenceFixture) string {
	t.Helper()
	defining := f.open(t, false)
	defining.StartRunner(ctx, nil)
	runReferenceOperation(t, ctx, defining, "server.define", referenceDefinition())
	if err := defining.Close(); err != nil {
		t.Fatal(err)
	}
	accepting := f.open(t, false)
	accepted, replayed, err := acceptReferenceOperation(t, ctx, accepting, "server.provision", referenceProvisionRequest())
	if closeErr := accepting.Close(); err == nil {
		err = closeErr
	}
	if err != nil || replayed || accepted.Record.Status != protocolstate.OperationPending {
		t.Fatalf("accept provision = %s, replayed %v, %v; want a new pending operation", accepted.Record.Status, replayed, err)
	}
	return accepted.Record.OperationID
}
