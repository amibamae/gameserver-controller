package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// These tests stop the controller normally, by ending its run, in the middle
// of one restore step, and start it again on the same files.

// restoreStopBeforeReply lets the adapter finish and ends the run before its
// reply arrives, which is uncertain only for a call that changes something.
func restoreStopBeforeReply(next adapterRuntime, stop func(), call adapterCall) (adapter.InvokeResponse, error) {
	if _, err := call.send(next); err != nil {
		return adapter.InvokeResponse{}, err
	}
	stop()
	_, read := restoreReadStep(store.OperationStep{StepID: call.request.Params.RequestContext.StepID, CapabilityName: call.request.Params.Capability})
	return adapter.InvokeResponse{}, &adapter.InvocationError{MayHaveSideEffects: !read, Cause: call.ctx.Err()}
}

var restoreStops = map[string]stoppedCall{"before the call": stopBeforeCall, "before the reply": restoreStopBeforeReply}

// stop runs the restore until the controller is stopped in step.
func (f *interruptedRestore) stop(t *testing.T, step string, call stoppedCall) {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	f.engine.adapters = stoppingAdapters{f.replies, step, call, stop}
	if _, err := f.engine.Run(ctx, f.id); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if ctx.Err() == nil {
		t.Fatalf("the restore ended without a call of %s", step)
	}
}

// TestRestoreKeepsAReadThatAControllerStopCutShort pins that a normal stop
// leaves a read as a crash does, and that the restarted controller repeats
// only that read.
func TestRestoreKeepsAReadThatAControllerStopCutShort(t *testing.T) {
	for name, call := range restoreStops {
		eachRestoreRead(t, func(t *testing.T, plan restoreReadPlan, read restoreReadCase) {
			t.Run(name, func(t *testing.T) {
				f := newInterruptedRestore(t, plan.start)
				f.stop(t, read.step, call)
				f.check(t, read.step, read.left(1))
				left := f.record(t)
				if len(left.Error) != 0 || len(operationStep(left, read.step).Error) != 0 {
					t.Errorf("the stop recorded an error: %s %s", left.Error, operationStep(left, read.step).Error)
				}
				f.restart(t)
				f.run(t)
				f.checkRestored(t, plan, read.step)
			})
		})
	}
}

// TestStopInARestoreWriteOrStartIsNotKept pins that a write that may have taken
// effect is held, that a start that took effect is found by inspecting the unit,
// and that a call which never left the controller fails the restore without the
// server looking intact.
func TestStopInARestoreWriteOrStartIsNotKept(t *testing.T) {
	for _, change := range restoreChanges {
		t.Run(change.step+"/before the call", func(t *testing.T) {
			f := newInterruptedRestore(t, true)
			f.stop(t, change.step, stopBeforeCall)
			f.checkReadFailure(t, restoreReadCase{change.step, change.during, protocolstate.ServerFailed, "unknown", change.generation}, 1)
		})
		t.Run(change.step+"/before the reply", func(t *testing.T) {
			f := newInterruptedRestore(t, true)
			f.stop(t, change.step, restoreStopBeforeReply)
			f.check(t, change.step, stoppedState{protocolstate.OperationReconciling, protocolstate.StepOutcomeUnknown, 1, change.during, "unknown", interruptedRestoreID})
			f.restart(t)
			f.run(t)
			if change.step == restoreStartStep {
				f.checkStartFound(t, 1)
				return
			}
			f.checkChangeHeld(t, change, true)
		})
	}
}

// checkReadFailure requires the step to have failed the restore and released
// the server, with what is known about its data.
func (f *interruptedRestore) checkReadFailure(t *testing.T, read restoreReadCase, attempt int) {
	t.Helper()
	f.check(t, read.step, read.failed(attempt))
	checkInvocationFailed(t, errorCode(f.record(t).Error))
	if server := restoreTestLogicalServer(t, f.restorePlanTestFixture); server.DataGenerationID != read.generation {
		t.Errorf("data generation = %q, want %q", server.DataGenerationID, read.generation)
	}
}

// TestRestoreReadThatFailsWhileTheControllerRunsIsNotKept pins that a
// cancellation or a deadline inside the adapter still fails the restore.
func TestRestoreReadThatFailsWhileTheControllerRunsIsNotKept(t *testing.T) {
	for name, cause := range map[string]error{"cancelled by the adapter": context.Canceled, "timed out in the adapter": context.DeadlineExceeded} {
		eachRestoreRead(t, func(t *testing.T, plan restoreReadPlan, read restoreReadCase) {
			t.Run(name, func(t *testing.T) {
				f := newInterruptedRestore(t, plan.start)
				f.engine.adapters = liveFailure{f.replies, read.step, func(context.Context) error { return cause }}
				f.run(t)
				f.checkReadFailure(t, read, 1)
			})
		})
	}
}

// interruptTwice uses up the first two of a read's three attempts.
func (f *interruptedRestore) interruptTwice(t *testing.T, read restoreReadCase) {
	t.Helper()
	for attempt := 1; attempt <= 2; attempt++ {
		f.stop(t, read.step, stopBeforeCall)
		f.check(t, read.step, read.left(attempt))
		f.restart(t)
	}
}

// TestRestoreFailsWhenAStopCutsItsLastReadShort pins what a stop in the last
// attempt leaves behind: a released server that is unchanged before the write,
// and failed with unknown data after it.
func TestRestoreFailsWhenAStopCutsItsLastReadShort(t *testing.T) {
	eachRestoreRead(t, func(t *testing.T, plan restoreReadPlan, read restoreReadCase) {
		f := newInterruptedRestore(t, plan.start)
		f.interruptTwice(t, read)
		f.stop(t, read.step, stopBeforeCall)
		f.checkReadFailure(t, read, 3)
		f.checkNextRestore(t)
	})
}

// checkNextRestore requires a new restore of the released server to write only
// once the unit is stopped, and then to finish.
func (f *interruptedRestore) checkNextRestore(t *testing.T) {
	t.Helper()
	f.restart(t)
	writes := f.sent("game.restore")
	if f.world.unit == "running" {
		refused := f.restoreAgain(t, "restore-while-running", 90)
		if code := errorCode(refused.Error); refused.Status != protocolstate.OperationFailed || code != "core.restore.runtime_unconfirmed" {
			t.Fatalf("restore of a running unit = %s: %s", refused.Status, refused.Error)
		}
		if sent := f.sent("game.restore"); sent != writes {
			t.Fatalf("restore of a running unit wrote %d times", sent-writes)
		}
		f.world.unit = "stopped"
	}
	if next := f.restoreAgain(t, "restore-again", 91); next.Status != protocolstate.OperationSucceeded {
		t.Fatalf("next restore = %s: %s", next.Status, next.Error)
	}
	server := restoreTestLogicalServer(t, f.restorePlanTestFixture)
	if server.LifecycleState != protocolstate.ServerStopped || server.DataGenerationID != "restore-restore-again" {
		t.Errorf("server = %s with generation %s after the next restore", server.LifecycleState, server.DataGenerationID)
	}
}

func (f *interruptedRestore) restoreAgain(t *testing.T, id string, proof byte) store.OperationRecord {
	t.Helper()
	f.acceptAgain(t, id, proof)
	return f.run(t)
}

// acceptAgain accepts a new restore of the released server, which the fixture
// follows from here on.
func (f *interruptedRestore) acceptAgain(t *testing.T, id string, proof byte) {
	t.Helper()
	next := f.newOperation(id, `{"backup_id":"backup-1","replace_existing_data":true,"approval_id":"approval-1"}`)
	next.IdempotencyKey, next.RequestFingerprint = id, f.record(t).RequestFingerprint
	next.Target.InstanceRef = json.RawMessage(startTestInstance)
	var err error
	if next.Steps, err = f.workflow.BuildPlan(t.Context(), next); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.operationStore.AcceptOperation(next, testProof(proof), []string{store.LogicalServerLockScope(startTestEnvID, startTestServerID)}); err != nil {
		t.Fatal(err)
	}
	f.id, f.replies.id = id, id
}

// TestRestoreHoldsAfterACrashInItsLastRead pins the limit of a crash: nothing
// failed the read before the controller died, so the restarted one can only
// hold it.
func TestRestoreHoldsAfterACrashInItsLastRead(t *testing.T) {
	eachRestoreRead(t, func(t *testing.T, plan restoreReadPlan, read restoreReadCase) {
		f := newInterruptedRestore(t, plan.start)
		f.interruptTwice(t, read)
		f.crash(t, read.step, false)
		f.restart(t)
		f.run(t)
		held := read.left(3)
		held.operation, held.step = protocolstate.OperationNeedsOperator, protocolstate.StepOutcomeUnknown
		f.check(t, read.step, held)
		if code := errorCode(f.record(t).Error); code != "core.operation.retry_limit" {
			t.Errorf("hold code = %s", code)
		}
	})
}
