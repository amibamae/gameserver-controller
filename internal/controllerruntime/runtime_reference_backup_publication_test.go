package controllerruntime

import (
	"bytes"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/workflow"
)

// Finish the adapter work for a second backup, then reopen the store before
// the engine commits the result. Only a completed operation is selectable.
func TestReferenceControllerRestartsBeforeBackupPublication(t *testing.T) {
	c, setup := startVerifiedBackup(t)
	if err := setup.Close(); err != nil {
		t.Fatal(err)
	}
	second := prepareSecondObject(t, c.f.dir, false)
	request := offlineReferenceBackup("before-publication")
	pending := c.stopBeforeBackupPublication(t, request)
	before := referenceCallCounts(t, c.f.dir)

	reopened := c.f.openConfig(t, c.text)
	cleanupReferenceController(t, reopened)
	saved, err := reopened.Store.GetOperation(pending.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	assertReferenceUpgradeIdentity(t, pending, saved.Record)
	c.assertCompetingBackupRefused(t, reopened, saved)
	c.assertUnpublishedBackup(t, reopened, saved.Record)

	// Discovery must finish the original operation without a client retry.
	reopened.StartRunner(c.ctx, nil)
	completed := waitReferenceOperation(t, c.ctx, reopened, pending.OperationID)
	assertReferenceUpgradeIdentity(t, pending, completed)
	requireReferenceLockReleased(t, reopened)
	c.assertPublishedReplay(t, reopened, request, completed)
	c.assertCurrentBackup(t, reopened, completed)
	assertReferenceBackupManifest(t, second, completed, c.resumed.DataGenerationID)
	assertReferenceBackupManifest(t, c.f.dir, c.good, c.generation)

	if !maps.Equal(before, referenceCallCounts(t, c.f.dir)) {
		t.Fatal("finishing or replaying the backup repeated an adapter call")
	}
	calls := assertReferenceCalls(t, c.f.dir, "storage", []string{"storage.object.put", "storage.object.get", "storage.object.put", "storage.object.get"})
	key := referenceServer + "/" + completed.OperationID + "/" + referenceBackupDataSet
	assertUploadTarget(t, calls[2].Input, key)
	assertSecondObject(t, second, key, false)
	data, err := os.ReadFile(filepath.Join(c.f.dir, referenceStoredObjectFile))
	if err != nil || string(data) != referenceBackupWorld {
		t.Fatalf("previous verified world did not survive: %v", err)
	}
	if referenceCallCapabilities(t, c.f.dir, "hosting", "hosting.instance.destroy") != 0 {
		t.Fatal("backup completion dispatched a destroy")
	}
}

// Use a fresh key while the recovered operation owns the server. Replaying
// the pending key here would submit a runner hint and mask broken discovery.
func (c verifiedBackupScenario) assertCompetingBackupRefused(t *testing.T, controller *Runtime, pending store.StoredOperation) {
	t.Helper()
	server, err := controller.Store.GetLogicalServer(referenceEnvironment, referenceServer)
	if err != nil {
		t.Fatal(err)
	}
	competing := offlineReferenceBackup("competing-before-publication")
	accepted, replay, err := acceptKeyedReferenceOperation(t, c.ctx, controller, competing)
	const want = "build trusted operation plan: server.backup requires a ready, degraded, or stopped logical server"
	if err == nil || err.Error() != want || replay || accepted.Record.OperationID != "" {
		t.Fatalf("competing backup = %q, replay %t, error %v, want refusal %q", accepted.Record.OperationID, replay, err, want)
	}
	after, err := controller.Store.GetOperation(pending.Record.OperationID)
	if err != nil || !reflect.DeepEqual(after, pending) {
		t.Fatalf("competing backup changed the pending operation or its revision: %v", err)
	}
	current, err := controller.Store.GetLogicalServer(referenceEnvironment, referenceServer)
	if err != nil || !reflect.DeepEqual(current, server) {
		t.Fatalf("competing backup changed the server or its revision: %v", err)
	}
}

// Use the real engine without a background runner to stop at a durable
// step boundary instead of racing the final result write.
func (c verifiedBackupScenario) stopBeforeBackupPublication(t *testing.T, request referenceRequest) store.OperationRecord {
	t.Helper()
	controller := c.f.openConfig(t, c.text)
	cleanupReferenceController(t, controller)
	accepted, replay, err := acceptKeyedReferenceOperation(t, c.ctx, controller, request)
	if err != nil || replay || accepted.Record.OperationID == c.good.OperationID {
		t.Fatalf("accept second backup: replay=%t err=%v", replay, err)
	}
	for range len(accepted.Record.Steps) + 2 {
		next, err := controller.Engine.Advance(c.ctx, accepted.Record.OperationID)
		if err != nil {
			t.Fatal(err)
		}
		if referenceStep(t, next.Record, "verify-stopped").Status == protocolstate.StepSucceeded {
			c.assertUnpublishedBackup(t, controller, next.Record)
			if err := controller.Close(); err != nil {
				t.Fatal(err)
			}
			return next.Record
		}
	}
	t.Fatal("second backup never reached its final stopped inspection")
	return store.OperationRecord{}
}

func (c verifiedBackupScenario) assertUnpublishedBackup(t *testing.T, controller *Runtime, candidate store.OperationRecord) {
	t.Helper()
	if candidate.Status != protocolstate.OperationRunning || len(candidate.Result) != 0 {
		t.Fatalf("premature backup result: %s %s", candidate.Status, candidate.Result)
	}
	for _, id := range []string{referenceBackupStepID("readback"), "validate-backup", "verify-stopped"} {
		assertReferenceStepStatus(t, candidate, id, protocolstate.StepSucceeded)
	}
	assertReferenceLock(t, controller.Store, candidate.OperationID)
	server := c.assertRecoverySelection(t, controller, candidate.OperationID, protocolstate.ServerBackingUp)
	assertNoDestroyEvidence(t, controller, server, map[string]string{
		c.good.OperationID:    staleReferenceBackupError,
		candidate.OperationID: incompleteReferenceBackupError,
	})
}

func (c verifiedBackupScenario) assertPublishedReplay(t *testing.T, controller *Runtime, request referenceRequest, completed store.OperationRecord) {
	t.Helper()
	for _, item := range []struct {
		request  referenceRequest
		original store.OperationRecord
	}{
		{request, completed},
		{referenceRequest{"server.backup", "server.backup", referenceBackupRequest()}, c.good},
	} {
		again, replay, err := acceptKeyedReferenceOperation(t, c.ctx, controller, item.request)
		if err != nil || !replay || again.Record.OperationID != item.original.OperationID {
			t.Fatalf("expected replay of backup %s, got %s: %v", item.original.OperationID, again.Record.OperationID, err)
		}
		if again.Record.Status != protocolstate.OperationSucceeded || !bytes.Equal(again.Record.Result, item.original.Result) {
			t.Fatalf("replay changed backup %s", item.original.OperationID)
		}
	}
}

func (c verifiedBackupScenario) assertCurrentBackup(t *testing.T, controller *Runtime, completed store.OperationRecord) {
	t.Helper()
	server := requireReferenceServerState(t, controller, protocolstate.ServerStopped)
	if server.DataGenerationID != c.resumed.DataGenerationID || !bytes.Equal(server.InstanceRef, c.resumed.InstanceRef) {
		t.Fatal("backup completion changed the instance or generation")
	}
	c.assertRecoveryAfterPublication(t, controller, server, completed)
	assertNoDestroyEvidence(t, controller, server, map[string]string{c.good.OperationID: staleReferenceBackupError})
	destroy, err := workflow.NewStoredDestroyBackupResolver(controller.Store, controller.Schemas, controller.referenceProfiles)
	if err != nil {
		t.Fatal(err)
	}
	current, err := destroy.ResolveVerifiedServerBackup(c.ctx, server, server.StorageProfile, completed.OperationID)
	if err != nil || !current.IntegrityVerified || current.BackupID != completed.OperationID {
		t.Fatalf("current generation evidence = %+v, %v", current, err)
	}
}

func (c verifiedBackupScenario) assertRecoveryAfterPublication(t *testing.T, controller *Runtime, server store.LogicalServer, completed store.OperationRecord) {
	t.Helper()
	restore, err := workflow.NewStoredRestoreBackupResolver(controller.Store, controller.Schemas, refusedRestoreObjects{})
	if err != nil {
		t.Fatal(err)
	}
	for _, backup := range []store.OperationRecord{c.good, completed} {
		selected, err := restore.ResolveServerRestoreBackup(c.ctx, server, server.StorageProfile, backup.OperationID)
		if err != nil || !selected.IntegrityVerified || !bytes.Equal(selected.Result, backup.Result) {
			t.Fatalf("restore selection changed backup %s: %v", backup.OperationID, err)
		}
	}
}
