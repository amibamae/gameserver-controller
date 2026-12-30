package workflow

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

// These tests run restore plans that were stored before the unit check after the
// write existed. Such a plan cannot notice that a process from before the write
// saved its old world while the controller was down. So nothing after its write
// is repeated: a crash holds the restore, and a controller stop fails it.

const restoreHeldForOperator = `{"category":"safety_blocked","code":"core.reconciliation.operator_required","message":"Automatic reconciliation cannot safely determine the external outcome.","operation_id":"restore-e2e","recovery":{"action":"operator_review","operator_required":true},"retryable":false}`

func newStoredRestore(t *testing.T, start bool) *interruptedRestore {
	t.Helper()
	f := newInterruptedRestoreWithout(t, start, restoreVerifyStoppedStep)
	if restorePlanChecksUnit(f.record(t)) {
		t.Fatal("the stored plan has the unit check")
	}
	return f
}

// checkHeld requires the restore to wait for an operator, with the interrupted
// step not sent again.
func (f *interruptedRestore) checkHeld(t *testing.T, read restoreReadCase) {
	t.Helper()
	held := read.left(1)
	held.operation, held.step = protocolstate.OperationNeedsOperator, protocolstate.StepOutcomeUnknown
	f.check(t, read.step, held)
	if got := f.record(t).Error; !equalJSON(got, json.RawMessage(restoreHeldForOperator)) {
		t.Errorf("error = %s, want %s", got, restoreHeldForOperator)
	}
}

// eachStoredRead runs check for the reads of both stored plans that come after
// the write, or for those that come before it.
func eachStoredRead(t *testing.T, afterWrite bool, check func(*testing.T, restoreReadPlan, restoreReadCase)) {
	t.Helper()
	eachRestoreRead(t, func(t *testing.T, plan restoreReadPlan, read restoreReadCase) {
		if read.step != restoreVerifyStoppedStep && (read.during != protocolstate.ServerStopped) == afterWrite {
			check(t, plan, read)
		}
	})
}

// TestStoredPlanRefusesAWorldSavedOverDuringAnOutage pins that a stored plan
// neither starts the server nor succeeds on a world that an old process saved
// over the restored one while the controller was down.
func TestStoredPlanRefusesAWorldSavedOverDuringAnOutage(t *testing.T) {
	inspect := restoreReadCase{restoreInspectStep, protocolstate.ServerRestoring, protocolstate.ServerFailed, "unknown", ""}
	eachRestorePlan(t, func(t *testing.T, plan restoreReadPlan) {
		f := newStoredRestore(t, plan.start)
		f.startBeforeWrite()
		f.crash(t, restoreInspectStep, true)
		f.world.stopUnit()
		f.outage(t, 72*time.Hour)
		f.run(t)
		f.checkHeld(t, inspect)
		f.checkSent(t, 1, 0)
		f.checkDisk(t, oldWorld)
	})
}

// TestStoredPlanRepeatsNoReadAfterItsWrite pins the crash and the controller stop
// in each of those reads.
func TestStoredPlanRepeatsNoReadAfterItsWrite(t *testing.T) {
	eachStoredRead(t, true, func(t *testing.T, plan restoreReadPlan, read restoreReadCase) {
		for name, acted := range map[string]bool{"crash before the call": false, "crash after the call": true} {
			t.Run(name, func(t *testing.T) {
				f := newStoredRestore(t, plan.start)
				f.crash(t, read.step, acted)
				f.restart(t)
				f.run(t)
				f.checkHeld(t, read)
			})
		}
		t.Run("stop", func(t *testing.T) {
			f := newStoredRestore(t, plan.start)
			f.stop(t, read.step, stopBeforeCall)
			f.checkReadFailure(t, read, 1)
		})
	})
}

// TestStoredPlanRepeatsAReadBeforeItsWrite pins that nothing is lost there: no
// data was replaced yet.
func TestStoredPlanRepeatsAReadBeforeItsWrite(t *testing.T) {
	eachStoredRead(t, false, func(t *testing.T, plan restoreReadPlan, read restoreReadCase) {
		f := newStoredRestore(t, plan.start)
		f.crash(t, read.step, true)
		f.restart(t)
		f.run(t)
		f.checkRestored(t, plan, read.step)
	})
}

// TestStoredPlanHoldsAfterACrashInItsStart pins that no state of the unit settles
// or repeats the start. The unit is not even inspected.
func TestStoredPlanHoldsAfterACrashInItsStart(t *testing.T) {
	for _, unit := range []string{"running", "stopped", "absent", "starting", "failed"} {
		for name, acted := range map[string]bool{"never started": false, "started": true} {
			t.Run(unit+", "+name, func(t *testing.T) {
				t.Parallel()
				f := newStoredRestore(t, true).crashInStart(t, acted, unit)
				f.run(t)
				f.checkChangeHeld(t, restoreChanges[1], acted)
				if inspections := f.sent("execution.unit.inspect"); inspections != 1 {
					t.Errorf("the unit was inspected %d times, want only before the write", inspections)
				}
			})
		}
	}
}

// TestStoredPlanFinishesWithoutAnInterruption pins that a stored plan is not
// refused for the evidence it lacks. It cannot tell that the unit already ran
// since the write.
func TestStoredPlanFinishesWithoutAnInterruption(t *testing.T) {
	for _, unit := range []string{"stopped", "running"} {
		t.Run(unit, func(t *testing.T) {
			eachRestorePlan(t, func(t *testing.T, plan restoreReadPlan) {
				f := newStoredRestore(t, plan.start)
				f.afterStep(restoreApplyStep, unit)
				f.run(t)
				f.checkFinished(t, plan)
			})
		})
	}
}
