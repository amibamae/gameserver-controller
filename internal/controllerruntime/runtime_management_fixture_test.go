package controllerruntime

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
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
	ManagementReferenceStorage     = referenceStorage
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
	case "server.backup":
		parameters = referenceBackupRequest()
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

// OpenFullLifecycle opens the reference controller with backup, restore
// and destroy enabled, and returns the configuration text for a restart.
// The streamed backup and restore transfers need Linux.
func (f ManagementReferenceFixture) OpenFullLifecycle(t *testing.T) (*Runtime, string) {
	t.Helper()
	return f.openWithRestore(t, referenceRestoreYAML)
}

// OpenWakeable is OpenFullLifecycle for a server that has opted in to
// restoring its own verified backup while server.provision replaces it.
func (f ManagementReferenceFixture) OpenWakeable(t *testing.T) (*Runtime, string) {
	t.Helper()
	return f.openWithRestore(t, referenceProvisionRestoreYAML)
}

func (f ManagementReferenceFixture) openWithRestore(t *testing.T, restoreYAML string) (*Runtime, string) {
	t.Helper()
	requireReferenceLocalStreams(t)
	text := f.f.backupConfigText(t, privateReferenceStreamRoot(t)) + restoreYAML + referenceAllowDestroyYAML
	return f.f.openConfig(t, text), text
}

// Reopen builds a controller from text over the fixture's existing store.
func (f ManagementReferenceFixture) Reopen(t *testing.T, text string) *Runtime {
	t.Helper()
	return f.f.openConfig(t, text)
}

// CallCounts returns the number of recorded calls per adapter capability.
func (f ManagementReferenceFixture) CallCounts(t *testing.T) map[string]int {
	t.Helper()
	return referenceCallCounts(t, f.f.dir)
}

// ManagementReferenceRestoreRequest replaces the current data with the
// backup under the approval, without starting the server afterwards.
func ManagementReferenceRestoreRequest(t *testing.T, backupID, approvalID string) json.RawMessage {
	t.Helper()
	return referenceJSON(t, referenceDocument{"operation_type": "server.restore", "parameters": referenceRestoreRequest(backupID, approvalID)})
}

// ManagementReferenceDestroyRequest destroys the reference instance after
// the verified backup, under the approval.
func ManagementReferenceDestroyRequest(t *testing.T, backupID, approvalID string) json.RawMessage {
	t.Helper()
	return referenceJSON(t, referenceDocument{"operation_type": "server.destroy", "parameters": referenceDestroyRequest(backupID, approvalID)})
}

// ManagementReferenceWakeRequest provisions a fresh VM for the destroyed
// reference server and restores exactly this backup onto it.
func ManagementReferenceWakeRequest(t *testing.T, backupID string) json.RawMessage {
	t.Helper()
	parameters := referenceProvisionRequest()
	parameters["restore_backup_id"] = backupID
	return referenceJSON(t, referenceDocument{"operation_type": "server.provision", "parameters": parameters})
}

// AssertRestoredWorld checks the exact bytes the game adapter restored.
func (f ManagementReferenceFixture) AssertRestoredWorld(t *testing.T) {
	t.Helper()
	assertReferenceRestoredBytes(t, f.f.dir)
}

// OpenManagementReferenceWithHeldCreate starts the same process fixture used
// by the restart tests, with the hosting reply withheld after VM creation.
func OpenManagementReferenceWithHeldCreate(t *testing.T) (ManagementReferenceFixture, *Runtime) {
	t.Helper()
	f := ManagementReferenceFixture{f: prepareReferenceFixture(t)}
	controller := f.f.open(t, true)
	cleanupReferenceController(t, controller)
	t.Cleanup(func() {
		if err := releaseReferenceProvider(f.f.dir); err != nil {
			t.Error(err)
		}
	})
	return f, controller
}

func (f ManagementReferenceFixture) AssertHeldCreate(t *testing.T, ctx context.Context, controller *Runtime, operationID string) string {
	t.Helper()
	key, err := pollReferenceMarker(ctx, filepath.Join(f.f.dir, referenceVMLedger))
	if err != nil {
		t.Fatalf("wait for scripted VM creation: %v", err)
	}
	current, err := controller.Store.GetOperation(operationID)
	if err != nil {
		t.Fatal(err)
	}
	assertReferenceInFlightCreate(t, current.Record)
	assertReferenceLock(t, controller.Store, operationID)
	assertReferenceUnknownCapacity(t, controller.Store, operationID, key)
	assertReferenceCalls(t, f.f.dir, "execution", []string{})
	assertReferenceCalls(t, f.f.dir, "game", []string{})
	return key
}

func (f ManagementReferenceFixture) AssertReconciledCreate(t *testing.T, controller *Runtime, operation store.OperationRecord, key string) {
	t.Helper()
	assertReferenceReady(t, controller, operation)
	assertReferenceCreateReconciled(t, controller, f.f.dir, operation, key)
}

// CapabilityCounts returns the number of recorded calls per capability.
func (f ManagementReferenceFixture) CapabilityCounts(t *testing.T) map[string]int {
	t.Helper()
	return referenceCapabilityCounts(t, f.f.dir)
}

// WaitManagementReferenceOperationState waits until operation id reaches
// expected and fails the test at any other end state.
func WaitManagementReferenceOperationState(t *testing.T, ctx context.Context, controller *Runtime, id string, expected protocolstate.OperationStatus) store.OperationRecord {
	t.Helper()
	return waitReferenceOperationState(t, ctx, controller, id, expected)
}

// SpoilStoredBackup changes the stored backup evidence the next readback
// sees: "corrupt" returns other bytes, "missing" removes the object and
// "version" replaces its stored version.
func (f ManagementReferenceFixture) SpoilStoredBackup(t *testing.T, how string) {
	t.Helper()
	spoil := map[string]func(*testing.T, string){"corrupt": spoilWithCorruption, "missing": spoilByRemoval, "version": spoilVersion}[how]
	if spoil == nil {
		t.Fatalf("unknown backup spoiling %q", how)
	}
	spoil(t, f.f.dir)
}

// HoldReply makes the scripted adapters apply capability's next call and
// withhold its reply until ReleaseHeldReply, as if the reply were lost.
func (f ManagementReferenceFixture) HoldReply(t *testing.T, capability string) {
	t.Helper()
	if err := referenceWriteJSON(filepath.Join(f.f.dir, referenceHoldReply), capability); err != nil {
		t.Fatal(err)
	}
}

// WaitHeldReply waits until the held call has taken effect.
func (f ManagementReferenceFixture) WaitHeldReply(t *testing.T, ctx context.Context) {
	t.Helper()
	if _, err := pollReferenceMarker(ctx, filepath.Join(f.f.dir, referenceHeldApplied)); err != nil {
		t.Fatalf("wait for the held reply: %v", err)
	}
}

// ReleaseHeldReply stops holding replies and ends any held call without an
// answer.
func (f ManagementReferenceFixture) ReleaseHeldReply(t *testing.T) {
	t.Helper()
	if err := os.Remove(filepath.Join(f.f.dir, referenceHoldReply)); err != nil {
		t.Fatal(err)
	}
	if err := referenceWriteJSON(filepath.Join(f.f.dir, referenceHeldReleased), "release"); err != nil {
		t.Fatal(err)
	}
}
