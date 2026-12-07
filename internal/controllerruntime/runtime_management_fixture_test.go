package controllerruntime

import (
	"context"
	"encoding/json"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/store"
	bolt "go.etcd.io/bbolt"
)

// ManagementReferenceFixture exposes the existing process fixtures only to
// external-package tests that exercise the API importing controllerruntime.
type ManagementReferenceFixture struct {
	f referenceFixture
}

const (
	ManagementReferenceServer      = referenceServer
	ManagementReferenceEnvironment = referenceEnvironment
)

func NewManagementReferenceFixture(t *testing.T) ManagementReferenceFixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("reference process adapters require Unix executable file modes")
	}
	return ManagementReferenceFixture{f: prepareReferenceFixture(t)}
}

func (f ManagementReferenceFixture) Open(t *testing.T, optedOut bool) *Runtime {
	t.Helper()
	text := f.f.configText(t, false)
	if optedOut {
		withoutProfile, _, found := strings.Cut(text, "      reference:\n")
		if !found {
			t.Fatal("fixture config has no reference lifecycle profile")
		}
		text = withoutProfile
	}
	return f.f.openConfig(t, text)
}

func ManagementReferenceRequest(t *testing.T, operation string) json.RawMessage {
	t.Helper()
	var parameters referenceDocument
	switch operation {
	case "server.define":
		parameters = referenceDefinition()
	case "server.provision":
		parameters = referenceProvisionRequest()
	case "server.stop":
		parameters = referenceDocument{"drain": false}
	case "server.start":
		parameters = referenceDocument{"expected_instance_ref": referenceInstance()}
	default:
		t.Fatalf("no reference request for %s", operation)
	}
	return referenceJSON(t, referenceDocument{"operation_type": operation, "parameters": parameters})
}

func WaitManagementReferenceOperation(t *testing.T, ctx context.Context, controller *Runtime, id string) store.OperationRecord {
	t.Helper()
	return waitReferenceOperation(t, ctx, controller, id)
}

func (f ManagementReferenceFixture) AssertLifecycleCalls(t *testing.T) {
	t.Helper()
	assertReferenceLifecycleCalls(t, f.f.dir)
}

func (f ManagementReferenceFixture) RemoveCompletedOperation(t *testing.T, id string) {
	t.Helper()
	db, err := bolt.Open(filepath.Join(f.f.dir, "state", "controller.db"), 0o600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	// Model retention expiry in the closed fixture, leaving the tombstone.
	if err := db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte("operations")).Delete([]byte(id))
	}); err != nil {
		t.Fatal(err)
	}
}
