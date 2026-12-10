package controllerruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

func TestReferenceControllerVerifiesUploadedBackupAfterRestart(t *testing.T) {
	requireReferenceLocalStreams(t)
	t.Run("exact version and bytes", func(t *testing.T) { verifyBackupAfterRestart(t, false) })
	t.Run("same-length corrupt bytes", func(t *testing.T) { verifyBackupAfterRestart(t, true) })
}

func verifyBackupAfterRestart(t *testing.T, corrupt bool) {
	t.Helper()
	fixture, config, setup, ctx := openReferenceBackupController(t)
	provisioned := provisionReferenceBackupServer(t, ctx, setup)
	if err := setup.Close(); err != nil {
		t.Fatal(err)
	}
	before := fixture.openConfig(t, config)
	cleanupReferenceController(t, before)
	uploaded := advanceReferenceBackupToUpload(t, ctx, before)
	assertReferenceUploadCheckpoint(t, before, uploaded)
	assertReferenceCalls(t, fixture.dir, "storage", []string{"storage.object.put"})
	if err := before.Close(); err != nil {
		t.Fatal(err)
	}

	if corrupt {
		if err := os.WriteFile(filepath.Join(fixture.dir, referenceCorruptReadback), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	restarted := fixture.openConfig(t, config)
	cleanupReferenceController(t, restarted)
	recovered, err := restarted.Store.GetOperation(uploaded.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	assertReferenceUploadCheckpoint(t, restarted, recovered.Record)
	assertReferenceUpgradeIdentity(t, uploaded, recovered.Record)
	restarted.StartRunner(ctx, nil)

	if corrupt {
		failed := waitReferenceOperationState(t, ctx, restarted, uploaded.OperationID, protocolstate.OperationFailed)
		assertReferenceUpgradeIdentity(t, uploaded, failed)
		assertReferenceBackupRefused(t, failed)
		assertReferenceBackupCalls(t, fixture.dir, false)
		return
	}
	completed := waitReferenceOperation(t, ctx, restarted, uploaded.OperationID)
	assertReferenceUpgradeIdentity(t, uploaded, completed)
	assertReferenceBackupCalls(t, fixture.dir, true)
	assertReferenceBackupResult(t, restarted, completed)
	assertReferenceBackupManifest(t, fixture.dir, completed, provisioned.DataGenerationID)
}

// Advance stops after a production commit. The restarted runner must
// discover this operation from the store without a replay or queue hint.
func advanceReferenceBackupToUpload(t *testing.T, ctx context.Context, controller *Runtime) store.OperationRecord {
	t.Helper()
	accepted, replayed, err := acceptReferenceOperation(t, ctx, controller, "server.backup", referenceBackupRequest())
	if err != nil || replayed {
		t.Fatalf("accept server.backup = replayed %v, %v", replayed, err)
	}
	uploadID := referenceBackupStepID("upload")
	for range len(accepted.Record.Steps) + 2 {
		advanced, err := controller.Engine.Advance(ctx, accepted.Record.OperationID)
		if err != nil {
			t.Fatalf("advance backup before readback: %v", err)
		}
		record := advanced.Record
		if referenceStep(t, record, uploadID).Status == protocolstate.StepSucceeded {
			return record
		}
		if record.Status != protocolstate.OperationRunning {
			t.Fatalf("backup reached %q before durable upload: %s", record.Status, record.Error)
		}
	}
	t.Fatal("backup did not reach its durable upload checkpoint")
	return store.OperationRecord{}
}

func assertReferenceUploadCheckpoint(t *testing.T, controller *Runtime, record store.OperationRecord) {
	t.Helper()
	if record.Status != protocolstate.OperationRunning || len(record.Result) != 0 {
		t.Fatalf("checkpoint status = %q, result = %s, want unverified running backup", record.Status, record.Result)
	}
	upload := assertReferenceStepStatus(t, record, referenceBackupStepID("upload"), protocolstate.StepSucceeded)
	readback := assertReferenceStepStatus(t, record, referenceBackupStepID("readback"), protocolstate.StepPending)
	if upload.Attempt != 1 || readback.Attempt != 0 || len(upload.Output) == 0 {
		t.Fatalf("upload attempt %d with output %s, readback attempt %d", upload.Attempt, upload.Output, readback.Attempt)
	}
	assertReferenceLock(t, controller.Store, record.OperationID)
}

func referenceBackupStepID(action string) string {
	digest := sha256.Sum256([]byte(referenceBackupDataSet))
	return action + "-" + hex.EncodeToString(digest[:])
}
