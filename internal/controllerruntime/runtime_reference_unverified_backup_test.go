package controllerruntime

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

// TestReferenceControllerNeverDestroysOnAnUnverifiedBackup runs a backup
// whose stored bytes come back corrupted, through a normally built
// controller. The bytes were uploaded but never proven, so that backup cannot
// authorize a destroy even with an approval for exactly that plan. The
// refusal reaches no adapter and binds no approval. Unlike
// TestReferenceControllerRetainsBackupAfterCorruptReadback, this server never
// had a good backup, and once one verifies the server can be destroyed.
func TestReferenceControllerNeverDestroysOnAnUnverifiedBackup(t *testing.T) {
	c, controller := openInterruptibleReferenceController(t)
	f, ctx := c.f, c.ctx
	provisionReferenceBackupServer(t, ctx, controller)
	runReferenceOperation(t, ctx, controller, "server.stop", referenceDocument{"drain": false})

	corrupt := filepath.Join(f.dir, referenceCorruptReadback)
	if err := os.WriteFile(corrupt, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	accepted, _, err := acceptKeyedReferenceOperation(t, ctx, controller, referenceRequest{"server.backup", "unverified-backup", referenceBackupRequest()})
	if err != nil {
		t.Fatal(err)
	}
	unverified := waitReferenceOperationState(t, ctx, controller, accepted.Record.OperationID, protocolstate.OperationFailed)
	assertReferenceBackupRefused(t, unverified)
	stopped := requireReferenceServerState(t, controller, protocolstate.ServerStopped)

	destroyWith := referenceDestroyApprovals(t, controller, stopped)
	request := destroyWith(unverified.OperationID)
	before := referenceCallCounts(t, f.dir)
	assertReferenceDestroyRefused(t, ctx, controller, request, incompleteReferenceBackupError)
	if after := referenceCallCounts(t, f.dir); !reflect.DeepEqual(after, before) {
		t.Fatalf("refused destroy reached adapters: %v -> %v", before, after)
	}
	approval, err := controller.Store.GetDestructiveApproval(request["approval_id"].(string))
	if err != nil || approval.BoundOperationID != "" {
		t.Fatalf("approval of the refused destroy is bound to %q, %v", approval.BoundOperationID, err)
	}
	requireReferenceServerState(t, controller, protocolstate.ServerStopped)

	if err := os.Remove(corrupt); err != nil {
		t.Fatal(err)
	}
	verified := runKeyedReferenceOperation(t, ctx, controller, referenceRequest{"server.backup", "verified-backup", referenceBackupRequest()})
	runReferenceOperation(t, ctx, controller, "server.destroy", destroyWith(verified.OperationID))
	requireReferenceServerState(t, controller, protocolstate.ServerDestroyed)
}
