package controllerruntime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/approval"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const (
	staleReferenceBackupError      = "stored backup does not prove the current generation of the exact instance"
	incompleteReferenceBackupError = "selected operation is not a completed backup of this server and environment"
	instanceDownBackupMessage      = "The exact provider instance is not active; the backup changed nothing."
)

// TestReferenceControllerBacksUpAgainAfterAResumeFailsReadiness runs a
// resumed backup through a normally built controller whose game then fails
// readiness. The server is left degraded on the new, known generation with
// its lock released, so a follow-up offline backup saves, stops and captures
// it. Neither the backup taken before the last start nor the backup whose
// resume failed can authorize destroy; the follow-up backup can.
func TestReferenceControllerBacksUpAgainAfterAResumeFailsReadiness(t *testing.T) {
	f, ctx, controller := openResumeReadinessController(t)
	provisionReferenceBackupServer(t, ctx, controller)
	runReferenceOperation(t, ctx, controller, "server.stop", referenceDocument{"drain": false})
	older := runReferenceBackup(t, ctx, controller)
	runReferenceOperation(t, ctx, controller, "server.start", referenceDocument{"expected_instance_ref": referenceInstance()})
	started := requireReferenceServerState(t, controller, protocolstate.ServerReady)

	resumed, degraded := degradeReferenceServerByBackup(t, ctx, f, controller)
	if degraded.DataGenerationID == started.DataGenerationID {
		t.Fatalf("server after the failed resume kept generation %q, want the one its restarted game writes to", started.DataGenerationID)
	}
	requireReferenceLockReleased(t, controller)

	followUp := runKeyedReferenceOperation(t, ctx, controller, offlineReferenceBackup("follow-up-backup"))
	stopped := requireReferenceServerState(t, controller, protocolstate.ServerStopped)
	// A missing or non-string value leaves captured empty, which the check below rejects.
	captured, _ := referenceResultData(t, followUp)["data_generation_id"].(string)
	if captured != degraded.DataGenerationID || stopped.DataGenerationID != captured || stopped.DataGenerationStatus != "known" {
		t.Fatalf("follow-up backup captured %q and left generation %q (%s), want %q captured and kept",
			captured, stopped.DataGenerationID, stopped.DataGenerationStatus, degraded.DataGenerationID)
	}

	destroyWith := referenceDestroyApprovals(t, controller, stopped)
	assertReferenceDestroyRefused(t, ctx, controller, destroyWith(older.OperationID), staleReferenceBackupError)
	assertReferenceDestroyRefused(t, ctx, controller, destroyWith(resumed.OperationID), incompleteReferenceBackupError)
	runReferenceOperation(t, ctx, controller, "server.destroy", destroyWith(followUp.OperationID))
	requireReferenceServerState(t, controller, protocolstate.ServerDestroyed)
}

// TestReferenceControllerBackupOfADegradedServerWithItsInstanceDown backs up
// a server degraded by a failed resume while the provider reports its exact
// instance stopped or in an unknown state. A stopped instance fails the
// backup before the game is asked to save, releases the server lock and
// leaves the server as it was, so a backup can run once the instance is
// back. An unknown state proves nothing, so the backup waits for an operator
// and keeps the lock.
func TestReferenceControllerBackupOfADegradedServerWithItsInstanceDown(t *testing.T) {
	for _, state := range []string{"stopped", "unknown"} {
		t.Run(state, func(t *testing.T) {
			f, ctx, controller := openResumeReadinessController(t)
			provisionReferenceBackupServer(t, ctx, controller)
			_, degraded := degradeReferenceServerByBackup(t, ctx, f, controller)
			if err := referenceWriteJSON(filepath.Join(f.dir, referenceVMState), state); err != nil {
				t.Fatal(err)
			}
			saves := referenceCallCapabilities(t, f.dir, "game", "game.save.request")
			accepted, replayed, err := acceptKeyedReferenceOperation(t, ctx, controller, offlineReferenceBackup("backup-while-down"))
			if err != nil || replayed {
				t.Fatalf("accept backup while the instance is %s = replayed %v, %v", state, replayed, err)
			}
			if state == "stopped" {
				requireDownBackupRefused(t, ctx, controller, accepted.Record.OperationID)
			} else {
				requireDownBackupHeld(t, ctx, controller, accepted.Record.OperationID)
			}
			if after := requireReferenceServerState(t, controller, protocolstate.ServerDegraded); after.DataGenerationID != degraded.DataGenerationID || after.DataGenerationStatus != "known" {
				t.Fatalf("backup while the instance is %s left generation %q (%s), want %q kept", state, after.DataGenerationID, after.DataGenerationStatus, degraded.DataGenerationID)
			}
			if calls := referenceCallCapabilities(t, f.dir, "game", "game.save.request"); calls != saves {
				t.Fatalf("backup while the instance is %s asked the game to save (%d -> %d calls)", state, saves, calls)
			}
			if state == "stopped" {
				requireBackupAfterInstanceReturns(t, ctx, f, controller)
			}
		})
	}
}

// openResumeReadinessController builds and starts a reference controller with
// backup and destroy enabled and a game adapter whose readiness reply the test
// can override.
func openResumeReadinessController(t *testing.T) (referenceFixture, context.Context, *Runtime) {
	t.Helper()
	requireReferenceLocalStreams(t)
	f := prepareReferenceFixture(t)
	text := f.backupConfigText(t, privateReferenceStreamRoot(t)) + referenceAllowDestroyYAML
	game := f.processAdapterYAML(t, referenceGame, "game", false)
	text = replaceReferenceConfig(t, text, game, replaceReferenceConfig(t, game, "TestHelperReferenceAdapter", "TestHelperReferenceStartReadinessAdapter"))
	controller := f.openConfig(t, text)
	cleanupReferenceController(t, controller)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	controller.StartRunner(ctx, func(message string, fields map[string]any) { t.Logf("runner: %s %v", message, fields) })
	return f, ctx, controller
}

// degradeReferenceServerByBackup runs a backup that resumes the ready server
// while its game fails readiness, then lets readiness pass again. It requires
// the backup to fail after the game started and the server to be degraded on
// a known generation.
func degradeReferenceServerByBackup(t *testing.T, ctx context.Context, f referenceFixture, controller *Runtime) (store.OperationRecord, store.LogicalServer) {
	t.Helper()
	override := filepath.Join(f.dir, referenceReadinessOverrideFile)
	if err := referenceWriteJSON(override, referenceReadinessOverride{CheckResult: "unknown"}); err != nil {
		t.Fatal(err)
	}
	accepted, replayed, err := acceptKeyedReferenceOperation(t, ctx, controller,
		referenceRequest{"server.backup", "resumed-backup", referenceDocument{"backup_profile": referenceBackupProfileID}})
	if err != nil || replayed {
		t.Fatalf("accept resumed server.backup = replayed %v, %v", replayed, err)
	}
	failed := waitReferenceOperationState(t, ctx, controller, accepted.Record.OperationID, protocolstate.OperationFailed)
	assertReferenceStepStatus(t, failed, "start-runtime", protocolstate.StepSucceeded)
	if err := os.Remove(override); err != nil {
		t.Fatal(err)
	}
	degraded := requireReferenceServerState(t, controller, protocolstate.ServerDegraded)
	if degraded.DataGenerationStatus != "known" || degraded.DataGenerationID == "" {
		t.Fatalf("server after the failed resume has generation %q (%s), want a known generation", degraded.DataGenerationID, degraded.DataGenerationStatus)
	}
	return failed, degraded
}

func offlineReferenceBackup(key string) referenceRequest {
	return referenceRequest{"server.backup", key, referenceDocument{"backup_profile": referenceBackupProfileID, "resume_after_backup": false}}
}

// requireDownBackupRefused requires the backup to fail with the stopped
// instance refusal and the server lock to be free.
func requireDownBackupRefused(t *testing.T, ctx context.Context, controller *Runtime, operationID string) {
	t.Helper()
	failed := waitReferenceOperationState(t, ctx, controller, operationID, protocolstate.OperationFailed)
	var problem struct{ Code, Message string }
	if err := json.Unmarshal(failed.Error, &problem); err != nil {
		t.Fatal(err)
	}
	if problem.Code != "core.safety.backup_precondition_unmet" || problem.Message != instanceDownBackupMessage {
		t.Fatalf("backup of a stopped instance failed with %s, want core.safety.backup_precondition_unmet: %s", failed.Error, instanceDownBackupMessage)
	}
	requireReferenceLockReleased(t, controller)
}

// requireDownBackupHeld requires the backup to wait for an operator because
// its own instance inspection succeeded and reported the state unknown, and
// to still hold the server lock.
func requireDownBackupHeld(t *testing.T, ctx context.Context, controller *Runtime, operationID string) {
	t.Helper()
	held := waitReferenceOperationState(t, ctx, controller, operationID, protocolstate.OperationNeedsOperator)
	inspect := referenceStep(t, held, "inspect-instance")
	var observed struct {
		State string `json:"state"`
	}
	if inspect.Status != protocolstate.StepSucceeded || json.Unmarshal(inspect.Output, &observed) != nil || observed.State != "unknown" {
		t.Fatalf("held backup inspected the instance as %s with %s, want a succeeded inspection reporting unknown", inspect.Status, inspect.Output)
	}
	lock, err := controller.Store.GetResourceLock(store.LogicalServerLockScope(referenceEnvironment, referenceServer))
	if err != nil || lock.OperationID != operationID {
		t.Fatalf("server lock while the backup waits for an operator = %+v, %v; want it held by %s", lock, err, operationID)
	}
}

// requireBackupAfterInstanceReturns brings the instance back and requires an
// offline backup to capture the degraded server.
func requireBackupAfterInstanceReturns(t *testing.T, ctx context.Context, f referenceFixture, controller *Runtime) {
	t.Helper()
	if err := os.Remove(filepath.Join(f.dir, referenceVMState)); err != nil {
		t.Fatal(err)
	}
	runKeyedReferenceOperation(t, ctx, controller, offlineReferenceBackup("backup-after-instance-returns"))
	requireReferenceServerState(t, controller, protocolstate.ServerStopped)
}

func requireReferenceLockReleased(t *testing.T, controller *Runtime) {
	t.Helper()
	lock, err := controller.Store.GetResourceLock(store.LogicalServerLockScope(referenceEnvironment, referenceServer))
	if !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("server lock = %+v, %v; want it released", lock, err)
	}
}

// referenceDestroyApprovals grants an exact destroy approval for the stopped
// server and each backup it is asked for, and returns the destroy request.
func referenceDestroyApprovals(t *testing.T, controller *Runtime, stopped store.LogicalServer) func(string) referenceDocument {
	t.Helper()
	manager, err := approval.NewManager(controller.Store)
	if err != nil {
		t.Fatal(err)
	}
	return func(backupID string) referenceDocument {
		exact := grantReferenceApproval(t, manager, approval.Plan{Action: "server.destroy", ServerID: referenceServer,
			EnvironmentID: referenceEnvironment, InstanceRef: stopped.InstanceRef, BackupID: backupID,
			BackupProfile: referenceStorage, DataGenerationID: stopped.DataGenerationID})
		return referenceDestroyRequest(backupID, exact)
	}
}
