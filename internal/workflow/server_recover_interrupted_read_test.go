package workflow

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// TestServerRecoverRepeatsAReadCutShortAfterTheRestart ends the controller
// during each read that follows the restart, by a crash and by a clean stop.
// The next controller repeats only that read and lets players back in.
func TestServerRecoverRepeatsAReadCutShortAfterTheRestart(t *testing.T) {
	for _, read := range []struct{ step, adapter, capability string }{
		{recoverVerifyRuntimeStep, "execution.fake", "execution.unit.inspect"},
		{recoverReadinessStep, "game.paper", "game.readiness.check"},
	} {
		for _, crash := range []bool{true, false} {
			name := read.step + "/clean stop"
			if crash {
				name = read.step + "/crash"
			}
			t.Run(name, func(t *testing.T) {
				f := newRecoverFixture(t)
				f.accept(t)
				f.cutShort(t, read.adapter, read.capability, crash)
				if step := operationStep(f.storedOperation(t), read.step); step.Status != protocolstate.StepRunning || step.Attempt != 1 {
					t.Fatalf("interrupted %s = %s/%d, want running/1", read.step, step.Status, step.Attempt)
				}
				f.scriptRepeat(t, recoverTestNewRuntime)
				settled := f.requireRun(t, f.reopen(t), protocolstate.OperationSucceeded)
				for _, step := range settled.Steps {
					want := 1
					if step.StepID == read.step {
						want = 2
					}
					if step.Attempt != want {
						t.Errorf("%s attempt = %d, want %d", step.StepID, step.Attempt, want)
					}
				}
			})
		}
	}
}

// cutShort runs the recovery until capability is called after the restart,
// then ends the controller before the reply is recorded.
func (f *recoverFixture) cutShort(t *testing.T, adapterID, capability string, crash bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	crashed := &atomic.Bool{}
	recorder := f.recorders[adapterID]
	recorder.after = func(called string) {
		if called != capability || f.log.count("execution.unit.restart") == 0 {
			return
		}
		if crash {
			crashed.Store(true)
			return
		}
		cancel()
	}
	recorder.failWhenDone = !crash
	engine := f.engine(t, &crashAfterRestartStore{BoltStore: f.store, crashed: crashed}, f.workflow)
	if _, err := engine.Run(ctx, f.operation.OperationID); err == nil || (crash && !errors.Is(err, errSimulatedCrash)) {
		t.Fatalf("interrupted run error = %v", err)
	}
	recorder.after, recorder.failWhenDone = nil, false
}

// TestServerRecoverKeepsOnlyReadsAfterTheRestart keeps reads before the drain
// and every change out of the retry.
func TestServerRecoverKeepsOnlyReadsAfterTheRestart(t *testing.T) {
	workflow := &ServerRecoverWorkflow{}
	recovery := store.OperationRecord{OperationType: "server.recover"}
	kept := map[string]bool{recoverVerifyRuntimeStep: true, recoverReadinessStep: true}
	for _, step := range []string{recoverInspectInstanceStep, recoverHealthStep, recoverInspectRuntimeStep, recoverDrainStep,
		recoverSaveStep, recoverRestartStep, recoverVerifyRuntimeStep, recoverReadinessStep, recoverRegisterStep} {
		if got := workflow.RetryInterruptedRead(recovery, store.OperationStep{StepID: step}); got != kept[step] {
			t.Errorf("keep interrupted %s = %v, want %v", step, got, kept[step])
		}
	}
	if workflow.RetryInterruptedRead(store.OperationRecord{OperationType: "server.stop"}, store.OperationStep{StepID: recoverReadinessStep}) {
		t.Error("a step of another operation was kept")
	}
}

// scriptRepeat scripts both reads after the restart to report runtimeID.
func (f *recoverFixture) scriptRepeat(t *testing.T, runtimeID string) {
	t.Helper()
	f.script(t, f.execution, "execution.unit.inspect", recoverUnitReply("running", runtimeID))
	f.script(t, f.game, "game.readiness.check", recoverReadinessReply(runtimeID, "pass", "pass", "pass"))
}

// TestServerRecoverRepeatedReadOfAnotherRuntime finds a different runtime
// when the interrupted read is repeated. It is not the one this operation
// started, so the backend stays drained.
func TestServerRecoverRepeatedReadOfAnotherRuntime(t *testing.T) {
	for _, read := range []struct {
		adapter, capability string
		status              protocolstate.OperationStatus
	}{
		{"execution.fake", "execution.unit.inspect", protocolstate.OperationNeedsOperator},
		{"game.paper", "game.readiness.check", protocolstate.OperationFailed},
	} {
		t.Run(read.capability, func(t *testing.T) {
			f := newRecoverFixture(t)
			f.accept(t)
			f.cutShort(t, read.adapter, read.capability, true)
			f.scriptRepeat(t, "paper-runtime-start-test-003")
			settled, err := f.reopen(t).Run(context.Background(), f.operation.OperationID)
			if err != nil || settled.Record.Status != read.status {
				t.Fatalf("run = %s, %v, %s; want %s", settled.Record.Status, err, settled.Record.Error, read.status)
			}
			f.requireNotRegistered(t)
		})
	}
}

// TestServerRecoverStopsRepeatingAReadAtTheAttemptLimit crashes during every
// attempt at the readiness check. The last allowed attempt is not followed by
// another one, and the backend stays drained for an operator.
func TestServerRecoverStopsRepeatingAReadAtTheAttemptLimit(t *testing.T) {
	const capability = "game.readiness.check"
	f := newRecoverFixture(t)
	f.accept(t)
	f.cutShort(t, "game.paper", capability, true)
	limit := f.engine(t, f.store, f.workflow).maxStepAttempts
	for attempt := 1; attempt < limit; attempt++ {
		f.scriptRepeat(t, recoverTestNewRuntime)
		f.reopen(t)
		f.workflow = f.newWorkflow(t, f.store)
		f.cutShort(t, "game.paper", capability, true)
	}
	settled, err := f.reopen(t).Run(context.Background(), f.operation.OperationID)
	if err != nil || settled.Record.Status != protocolstate.OperationNeedsOperator {
		t.Fatalf("run = %s, %v; want needs_operator", settled.Record.Status, err)
	}
	code, message := operationError(t, settled.Record.Error)
	if code != "core.operation.retry_limit" || message != "The safe retry limit for this step has been reached." {
		t.Fatalf("suspension = %s: %s", code, message)
	}
	if got := f.log.count(capability); got != limit {
		t.Fatalf("readiness calls = %d, want the limit %d", got, limit)
	}
	f.requireNotRegistered(t)
}
