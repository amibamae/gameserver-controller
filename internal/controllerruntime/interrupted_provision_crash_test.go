package controllerruntime

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

// TestReferenceControllerFinishesAProvisionKilledAfterTheVMExists kills the
// controller process, rather than closing it, during each read-only step of
// an ordinary provision after the provider create. Startup marks the cut-off
// read outcome_unknown, provision reconciliation repeats only that read, and
// the provision reaches ready on the one VM with every writing call made
// once.
func TestReferenceControllerFinishesAProvisionKilledAfterTheVMExists(t *testing.T) {
	for _, read := range provisionReadsWithoutRestore() {
		t.Run(read.capability, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			f := prepareReferenceFixture(t)
			operationID := killReferenceDuringRead(t, ctx, f, read.capability)
			requireInterruptedRead(t, f.dir, operationID, read.step)

			controller := f.open(t, false)
			cleanupReferenceController(t, controller)
			requireRecoveredRead(t, controller, operationID, read.step)
			controller.StartRunner(ctx, nil)
			provisioned := waitReferenceOperation(t, ctx, controller, operationID)
			requireOnlyRepeat(t, provisioned, read.step)
			requireCallsOnce(t, f.dir, "hosting.instance.create", "hosting.bootstrap.deliver",
				"game.install", "execution.unit.create", "execution.unit.start")
			assertReferenceReady(t, controller, provisioned)
		})
	}
}

// killReferenceDuringRead runs the crash helper controller, which defines
// and provisions the reference server, withholds the reply of capability
// after the adapter applied it, and kills the controller with the call
// outstanding. It then lifts the hold so the restarted controller's repeat
// is answered, and returns the provision's operation ID.
func killReferenceDuringRead(t *testing.T, ctx context.Context, f referenceFixture, capability string) string {
	t.Helper()
	f.load(t, f.configText(t, false))
	return killReferenceDuringCall(t, ctx, f, capability)
}

// killReferenceDuringCall does the same for the configuration and the state
// already in the fixture directory.
func killReferenceDuringCall(t *testing.T, ctx context.Context, f referenceFixture, capability string) string {
	t.Helper()
	hold := filepath.Join(f.dir, referenceHoldReply)
	if err := referenceWriteJSON(hold, capability); err != nil {
		t.Fatal(err)
	}
	child, logPath := launchReferenceCrashProcess(t, ctx, f)
	t.Cleanup(func() { cleanupHeldReadProcess(t, child, f.dir) })
	operationID := waitReferenceMarker(t, ctx, f.dir, referenceOperationFile, logPath)
	waitReferenceMarker(t, ctx, f.dir, referenceHeldApplied, logPath)
	killReferenceController(t, child, logPath)
	if err := os.Remove(hold); err != nil {
		t.Fatal(err)
	}
	releaseHeldRead(t, f.dir)
	return operationID
}

// cleanupHeldReadProcess reaps the helper if a failed test left it running
// and releases the held call, so its orphaned adapter process can exit.
func cleanupHeldReadProcess(t *testing.T, child *exec.Cmd, directory string) {
	t.Helper()
	reapReferenceChild(child)
	if !referenceFileExists(directory, referenceHeldReleased) {
		releaseHeldRead(t, directory)
	}
}

func releaseHeldRead(t *testing.T, directory string) {
	t.Helper()
	if err := referenceWriteJSON(filepath.Join(directory, referenceHeldReleased), "release"); err != nil {
		t.Error(err)
	}
}

// requireRecoveredRead checks what startup made of the read the crash cut
// off: the step outcome_unknown on its first attempt and the operation
// waiting for reconciliation, before the runner repeats anything.
func requireRecoveredRead(t *testing.T, controller *Runtime, operationID, stepID string) {
	t.Helper()
	current, err := controller.Store.GetOperation(operationID)
	if err != nil {
		t.Fatal(err)
	}
	step := referenceStep(t, current.Record, stepID)
	if current.Record.Status != protocolstate.OperationReconciling || step.Status != protocolstate.StepOutcomeUnknown || step.Attempt != 1 {
		t.Fatalf("startup after the crash left operation %s, %s %s on attempt %d; want reconciling, outcome_unknown, attempt 1",
			current.Record.Status, stepID, step.Status, step.Attempt)
	}
}
