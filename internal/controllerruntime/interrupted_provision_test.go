package controllerruntime

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// provisionReadsAfterCreate are the read-only steps a provision or wake runs
// once its VM exists, with the capability each one calls.
type provisionRead struct{ capability, step string }

var provisionReadsAfterCreate = []provisionRead{
	{"hosting.instance.wait", "wait-instance-active"},
	{"hosting.bootstrap.inspect", "inspect-bootstrap"},
	{"game.restore.inspect", "inspect-restore"},
	{"execution.unit.inspect", "inspect-unit"},
	{"game.readiness.check", "check-readiness"},
}

// provisionReadsWithoutRestore are the reads after the create of a provision
// that restores no backup, so it has no restore inspection.
func provisionReadsWithoutRestore() []provisionRead {
	var reads []provisionRead
	for _, read := range provisionReadsAfterCreate {
		if read.step != "inspect-restore" {
			reads = append(reads, read)
		}
	}
	return reads
}

// TestReferenceControllerFinishesAWakeStoppedAfterTheVMExists stops the
// controller during each read-only step that runs after the provider create.
// The stopped step stays running, exactly as a crash leaves it, and the
// restarted controller repeats only that read. The wake reaches ready on the
// one VM with one create, one restore and one unit start.
func TestReferenceControllerFinishesAWakeStoppedAfterTheVMExists(t *testing.T) {
	for _, read := range provisionReadsAfterCreate {
		t.Run(read.capability, func(t *testing.T) {
			c := openColdReference(t)
			interrupted := c.interrupt(t, c.controller, read.capability, c.wake(c.backup.OperationID))
			requireInterruptedRead(t, c.f.dir, interrupted.OperationID, read.step)

			c.controller = c.start(t)
			woken := waitReferenceOperation(t, c.ctx, c.controller, interrupted.OperationID)
			requireOnlyRepeat(t, woken, read.step)
			c.requireNewCalls(t, map[string]int{"hosting.instance.create": 1, "storage.object.get": 1,
				"game.restore": 1, "execution.unit.create": 1, "execution.unit.start": 1})
			c.requireRestoredReady(t, woken)
		})
	}
}

// TestReferenceControllerFinishesAProvisionStoppedAfterTheVMExists stops an
// ordinary provision, with no backup to restore, during each read-only step
// after the provider create. The restarted controller repeats only the
// stopped read and reaches ready on the one VM, with every writing call made
// once.
func TestReferenceControllerFinishesAProvisionStoppedAfterTheVMExists(t *testing.T) {
	for _, read := range provisionReadsWithoutRestore() {
		t.Run(read.capability, func(t *testing.T) {
			f := prepareReferenceFixture(t)
			c := newInterruptedReference(t, f, f.configText(t, false))
			controller := c.start(t)
			runReferenceOperation(t, c.ctx, controller, "server.define", referenceDefinition())
			interrupted := c.interrupt(t, controller, read.capability,
				referenceRequest{"server.provision", "server.provision", referenceProvisionRequest()})
			requireInterruptedRead(t, f.dir, interrupted.OperationID, read.step)

			controller = c.start(t)
			provisioned := waitReferenceOperation(t, c.ctx, controller, interrupted.OperationID)
			requireOnlyRepeat(t, provisioned, read.step)
			requireCallsOnce(t, f.dir, "hosting.instance.create", "hosting.bootstrap.deliver",
				"game.install", "execution.unit.create", "execution.unit.start")
			assertReferenceReady(t, controller, provisioned)
		})
	}
}

// requireCallsOnce checks that each capability reached its adapter exactly
// once across the restart.
func requireCallsOnce(t *testing.T, directory string, capabilities ...string) {
	t.Helper()
	for _, capability := range capabilities {
		category, _, _ := strings.Cut(capability, ".")
		if calls := referenceCallCapabilities(t, directory, category, capability); calls != 1 {
			t.Errorf("%s called %d times across the restart, want 1", capability, calls)
		}
	}
}

// requireInterruptedRead checks the stored state a stop left behind: the
// operation still running and holding the server lock, and the read on its
// first attempt with no reply and no error.
func requireInterruptedRead(t *testing.T, directory, operationID, stepID string) {
	t.Helper()
	durable, err := store.OpenBolt(filepath.Join(directory, "state", "controller.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := durable.Close(); err != nil {
			t.Error(err)
		}
	}()
	current, err := durable.GetOperation(operationID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Record.Status != protocolstate.OperationRunning || len(current.Record.Error) != 0 {
		t.Fatalf("stopped provision status = %q, error %s; want running without an error", current.Record.Status, current.Record.Error)
	}
	step := assertReferenceStepStatus(t, current.Record, stepID, protocolstate.StepRunning)
	if step.Attempt != 1 || len(step.Output) != 0 || len(step.Error) != 0 {
		t.Fatalf("stopped %s attempt %d, output %s, error %s; want the first attempt without a reply", stepID, step.Attempt, step.Output, step.Error)
	}
	assertReferenceLock(t, durable, operationID)
}

// requireOnlyRepeat checks that the restart repeated the stopped step once
// and every other step ran on its first attempt.
func requireOnlyRepeat(t *testing.T, operation store.OperationRecord, stopped string) {
	t.Helper()
	for _, step := range operation.Steps {
		want := 1
		if step.StepID == stopped {
			want = 2
		}
		if step.Attempt != want {
			t.Errorf("%s attempt = %d, want %d: only the stopped %s repeats", step.StepID, step.Attempt, want, stopped)
		}
	}
}
