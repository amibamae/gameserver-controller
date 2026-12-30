package workflow

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// These tests pin what a restore concludes from the unit it finds after its
// write. A process from before the write holds the old world, and saves it over
// the restored one when it stops.

const (
	restoreUnitNotStopped = `{"category":"safety_blocked","code":"core.restore.runtime_not_stopped","message":"The exact target unit was not seen stopped after the restore write. A runtime from before the write may save its old data over the restored data. No runtime start was issued.","operation_id":"restore-e2e","recovery":{"action":"inspect_operation","operator_required":true},"retryable":false}`
	restoreUnitCheckLate  = `{"category":"safety_blocked","code":"core.restore.runtime_check_late","message":"The exact target unit was seen stopped, but not within 60 seconds after the restore write. A runtime from before the write may have saved its old data over the restored data before it stopped. No runtime start was issued.","operation_id":"restore-e2e","recovery":{"action":"inspect_operation","operator_required":true},"retryable":false}`
	restoreUnitChanged    = `{"category":"safety_blocked","code":"core.restore.runtime_unit_changed","message":"The trusted restore profile no longer names the execution unit that this restore planned to start. No runtime start was issued. The restored data was verified, and the server is left failed and unlocked.","operation_id":"restore-e2e","recovery":{"action":"inspect_operation","operator_required":true},"retryable":false}`
)

// eachRestorePlan runs check for a restore that starts the server and for one
// that leaves it stopped.
func eachRestorePlan(t *testing.T, check func(*testing.T, restoreReadPlan)) {
	t.Helper()
	for _, plan := range restoreReadPlans {
		t.Run(plan.name, func(t *testing.T) {
			t.Parallel()
			check(t, plan)
		})
	}
}

// checkFinished requires a succeeded restore on one write and, when it was asked
// for, one start.
func (f *interruptedRestore) checkFinished(t *testing.T, plan restoreReadPlan) {
	t.Helper()
	f.check(t, restoreInspectStep, stoppedState{protocolstate.OperationSucceeded, protocolstate.StepSucceeded, 1, plan.server, "known", ""})
	if plan.start {
		f.checkStartFound(t, 1)
		return
	}
	f.checkSent(t, 1, 0)
}

// checkRefusedAt requires a failed restore that never sent the given step or its
// start, and a released, failed server.
func (f *interruptedRestore) checkRefusedAt(t *testing.T, stepID, data, generation, wantError string) {
	t.Helper()
	f.check(t, stepID, stoppedState{protocolstate.OperationFailed, protocolstate.StepPending, 0, protocolstate.ServerFailed, data, ""})
	if got := f.record(t).Error; !equalJSON(got, json.RawMessage(wantError)) {
		t.Errorf("error = %s, want %s", got, wantError)
	}
	if server := restoreTestLogicalServer(t, f.restorePlanTestFixture); server.DataGenerationID != generation {
		t.Errorf("data generation = %q, want %q", server.DataGenerationID, generation)
	}
	f.checkSent(t, 1, 0)
}

// checkUnproven requires a restore that ended before its data was inspected.
func (f *interruptedRestore) checkUnproven(t *testing.T, wantError string) {
	t.Helper()
	f.checkRefusedAt(t, restoreInspectStep, "unknown", "", wantError)
}

// startBeforeWrite starts the unit by hand after the restore saw it stopped, so
// that a process holds the old world during the write.
func (f *interruptedRestore) startBeforeWrite() {
	f.world.after = func(answered string) {
		if answered == restoreInspectRuntimeStep {
			f.world.startUnit()
		}
	}
}

// runThrough advances the restore until the store holds the reply of a step, and
// leaves the next one unclaimed.
func (f *interruptedRestore) runThrough(t *testing.T, stepID string) {
	t.Helper()
	for operationStep(f.record(t), stepID).Status != protocolstate.StepSucceeded {
		advanced, err := f.engine.Advance(t.Context(), f.id)
		if err != nil {
			t.Fatal(err)
		}
		if status := advanced.Record.Status; runSettled(status) {
			t.Fatalf("the restore is %s before %s succeeded", status, stepID)
		}
	}
}

// editStored changes the stored restore while the controller is down, and
// restarts the controller.
func (f *interruptedRestore) editStored(t *testing.T, edit func(*store.OperationRecord)) {
	t.Helper()
	if err := f.operationStore.Close(); err != nil {
		t.Fatal(err)
	}
	editStoredOperation(t, f.storePath, f.id, edit)
	f.operationStore = reopenRestoreTestStore(t, f.operationStore, f.storePath)
	f.restart(t)
}

// outage moves everything that the restore has recorded into the past, as if the
// controller had been down that long, and restarts the controller.
func (f *interruptedRestore) outage(t *testing.T, down time.Duration) {
	t.Helper()
	f.editStored(t, func(record *store.OperationRecord) {
		record.CreatedAt, record.UpdatedAt = record.CreatedAt.Add(-down), record.UpdatedAt.Add(-down)
		moved := []*time.Time{record.StartedAt}
		for i := range record.Steps {
			moved = append(moved, record.Steps[i].StartedAt, record.Steps[i].CompletedAt)
		}
		for _, at := range moved {
			if at != nil {
				*at = at.Add(-down)
			}
		}
	})
}

// checkDisk requires the world that is on the server now.
func (f *interruptedRestore) checkDisk(t *testing.T, want string) {
	t.Helper()
	if f.world.disk != want {
		t.Errorf("the server has the %s, want the %s", f.world.disk, want)
	}
}

// TestRestoreNeverTrustsAUnitNotSeenDownAfterTheWrite pins that a unit which is
// not down after the write ends the restore, whether or not it was to start the
// unit, and that the next one waits until someone has stopped it.
func TestRestoreNeverTrustsAUnitNotSeenDownAfterTheWrite(t *testing.T) {
	for _, unit := range []string{"running", "starting", "stopping", "failed", "unknown"} {
		t.Run(unit, func(t *testing.T) {
			eachRestorePlan(t, func(t *testing.T, plan restoreReadPlan) {
				f := newInterruptedRestore(t, plan.start)
				f.afterStep(restoreApplyStep, unit)
				f.run(t)
				f.checkUnproven(t, restoreUnitNotStopped)
				f.world.after = nil
				f.checkNextRestoreNeedsAStop(t)
			})
		})
	}
}

// interruptedUnitChecks are the ways in which an outage can meet the unit check:
// before it was claimed, and before or after its adapter answered.
var interruptedUnitChecks = map[string]func(*testing.T, *interruptedRestore){
	"before a first check": func(t *testing.T, f *interruptedRestore) { f.runThrough(t, restoreApplyStep) },
	"before the call":      func(t *testing.T, f *interruptedRestore) { f.crash(t, restoreVerifyStoppedStep, false) },
	"after the call":       func(t *testing.T, f *interruptedRestore) { f.crash(t, restoreVerifyStoppedStep, true) },
}

// TestRestoreRefusesAWorldSavedOverDuringAnOutage pins that a unit which is seen
// down only long after the write proves nothing: a process from before the write
// may have saved the old world while it stopped. The restore then neither sends a
// start nor succeeds without one, and a new restore puts the backup in place again.
func TestRestoreRefusesAWorldSavedOverDuringAnOutage(t *testing.T) {
	for name, interrupt := range interruptedUnitChecks {
		t.Run(name, func(t *testing.T) {
			eachRestorePlan(t, func(t *testing.T, plan restoreReadPlan) {
				f := newInterruptedRestore(t, plan.start)
				f.startBeforeWrite()
				interrupt(t, f)
				f.world.stopUnit()
				f.checkDisk(t, oldWorld)
				f.outage(t, restoreUnitCheckWindow+time.Second)
				f.run(t)
				f.checkUnproven(t, restoreUnitCheckLate)
				f.world.after = nil
				f.checkNextRestore(t)
				f.checkDisk(t, restoredWorld)
			})
		})
	}
}

// TestRestoreRefusesAUnitStillRunningAfterAnOutage pins that only the answer of
// the repeated check counts, however short the outage was.
func TestRestoreRefusesAUnitStillRunningAfterAnOutage(t *testing.T) {
	for name, interrupt := range interruptedUnitChecks {
		t.Run(name, func(t *testing.T) {
			eachRestorePlan(t, func(t *testing.T, plan restoreReadPlan) {
				f := newInterruptedRestore(t, plan.start)
				f.startBeforeWrite()
				interrupt(t, f)
				f.restart(t)
				f.run(t)
				f.checkUnproven(t, restoreUnitNotStopped)
			})
		})
	}
}

// TestRestoreContinuesAfterAQuickRestartAtItsUnitCheck pins that a short outage
// does not cost the restore.
func TestRestoreContinuesAfterAQuickRestartAtItsUnitCheck(t *testing.T) {
	for name, interrupt := range interruptedUnitChecks {
		t.Run(name, func(t *testing.T) {
			eachRestorePlan(t, func(t *testing.T, plan restoreReadPlan) {
				f := newInterruptedRestore(t, plan.start)
				interrupt(t, f)
				f.outage(t, restoreUnitCheckWindow/3)
				f.run(t)
				f.checkFinished(t, plan)
				f.checkDisk(t, restoredWorld)
			})
		})
	}
}

// TestRestoreRefusesACheckRecordedBeforeItsWriteEnded pins that a check counts
// only after the write. The store never records such times itself.
func TestRestoreRefusesACheckRecordedBeforeItsWriteEnded(t *testing.T) {
	eachRestorePlan(t, func(t *testing.T, plan restoreReadPlan) {
		f := newInterruptedRestore(t, plan.start)
		f.runThrough(t, restoreVerifyStoppedStep)
		f.editStored(t, func(record *store.OperationRecord) {
			before := operationStep(*record, restoreApplyStep).CompletedAt.Add(-time.Nanosecond)
			check := &record.Steps[operationStepIndex(*record, restoreVerifyStoppedStep)]
			check.StartedAt, check.CompletedAt = &before, &before
		})
		f.run(t)
		f.checkUnproven(t, restoreUnitCheckLate)
	})
}

const (
	restoreReadFailed = `{"category":"provider_failure","code":"core.adapter.invocation_failed","message":"The adapter call failed before a side effect was confirmed.","operation_id":"restore-e2e","recovery":{"action":"inspect_operation","operator_required":true},"retryable":false}`
	restoreRetryLimit = `{"category":"safety_blocked","code":"core.operation.retry_limit","message":"The safe retry limit for this step has been reached.","operation_id":"restore-e2e","recovery":{"action":"operator_review","operator_required":true},"retryable":false}`
)

// TestInterruptedUnitCheckWithoutARetry pins retry_limit 0. A controller stop in
// the check fails the restore and releases the server. A crash there holds it.
func TestInterruptedUnitCheckWithoutARetry(t *testing.T) {
	read := restoreReadCase{restoreVerifyStoppedStep, protocolstate.ServerRestoring, protocolstate.ServerFailed, "unknown", ""}
	checkError := func(t *testing.T, f *interruptedRestore, want string) {
		t.Helper()
		if got := f.record(t).Error; !equalJSON(got, json.RawMessage(want)) {
			t.Errorf("error = %s, want %s", got, want)
		}
		f.checkSent(t, 1, 0)
	}
	eachRestorePlan(t, func(t *testing.T, plan restoreReadPlan) {
		t.Run("stop", func(t *testing.T) {
			f := newInterruptedRestore(t, plan.start)
			f.engine.maxStepAttempts = 1
			f.stop(t, read.step, stopBeforeCall)
			f.checkReadFailure(t, read, 1)
			checkError(t, f, restoreReadFailed)
			f.checkNextRestore(t)
		})
		t.Run("crash", func(t *testing.T) {
			f := newInterruptedRestore(t, plan.start)
			f.crash(t, read.step, false)
			f.restart(t)
			f.engine.maxStepAttempts = 1
			f.run(t)
			f.check(t, read.step, stoppedState{protocolstate.OperationNeedsOperator, protocolstate.StepOutcomeUnknown, 1, protocolstate.ServerRestoring, "unknown", interruptedRestoreID})
			checkError(t, f, restoreRetryLimit)
		})
	})
}

// TestRestoreContinuesLongAfterItsUnitCheck pins that the age of the check does
// not matter once it passed: nothing from before the write runs any more.
func TestRestoreContinuesLongAfterItsUnitCheck(t *testing.T) {
	for _, through := range []string{restoreVerifyStoppedStep, restoreInspectStep} {
		t.Run(through, func(t *testing.T) {
			eachRestorePlan(t, func(t *testing.T, plan restoreReadPlan) {
				if through == restoreInspectStep && !plan.start {
					return // This restore ends with that step.
				}
				f := newInterruptedRestore(t, plan.start)
				f.runThrough(t, through)
				f.outage(t, 72*time.Hour)
				f.run(t)
				f.checkFinished(t, plan)
				f.checkDisk(t, restoredWorld)
			})
		})
	}
}

// TestRestoreDoesNotNoticeAQuickSave pins two known limits, not a wanted result.
// In both, a process from before the write saves the old world over the restored
// one, and the restore still succeeds.
func TestRestoreDoesNotNoticeAQuickSave(t *testing.T) {
	// The unit was down within the window, and nothing shows since when.
	t.Run("stopped before the check", func(t *testing.T) {
		eachRestorePlan(t, func(t *testing.T, plan restoreReadPlan) {
			f := newInterruptedRestore(t, plan.start)
			f.startBeforeWrite()
			f.runThrough(t, restoreApplyStep)
			f.world.stopUnit()
			f.run(t)
			f.checkFinished(t, plan)
			f.checkDisk(t, oldWorld)
		})
	})
	// The write ended during the outage and is recorded as finished only when the
	// restarted controller asks for its outcome.
	t.Run("write settled after an outage", func(t *testing.T) {
		eachRestorePlan(t, func(t *testing.T, plan restoreReadPlan) {
			f := newInterruptedRestore(t, plan.start)
			f.startBeforeWrite()
			f.world.accepts = true
			f.run(t)
			f.check(t, restoreApplyStep, stoppedState{protocolstate.OperationWaiting, protocolstate.StepWaiting, 1, protocolstate.ServerRestoring, "unknown", interruptedRestoreID})
			f.world.stopUnit()
			f.outage(t, 72*time.Hour)
			f.run(t)
			f.checkFinished(t, plan)
			f.checkDisk(t, oldWorld)
		})
	})
}

// TestRestoreNeverStartsAUnitTheProfileNoLongerNames pins that a first start,
// which may come long after the plan, is sent only to the server's own unit. The
// restored data stays known, and a new restore plans the new unit.
func TestRestoreNeverStartsAUnitTheProfileNoLongerNames(t *testing.T) {
	t.Parallel()
	f := newInterruptedRestore(t, true)
	f.runThrough(t, restoreInspectStep)
	changed := f.profile
	changed.UnitRef = restoreR3Patch(t, changed.UnitRef, "another-unit", "external_id")
	f.workflow.profiles = staticServerRestoreProfileResolver{changed}
	f.run(t)
	f.checkRefusedAt(t, restoreStartStep, "known", generationRestored, restoreUnitChanged)
	f.checkNextRestore(t)
}

const (
	unitNotSeenDown = "the exact unit was not seen stopped after the restore write"
	unitSeenLate    = "the exact unit was not seen stopped soon enough after the restore write"
)

// restoreUnitCheckAnswered records a check that was claimed right after the write.
func restoreUnitCheckAnswered(attempt int, observed, recorded time.Time) func(*testing.T, *restoreR3Fixture) {
	return func(t *testing.T, f *restoreR3Fixture) {
		restoreR3Output(restoreVerifyStoppedStep, observed.Format(time.RFC3339Nano), "observed_at")(t, f)
		check := f.step(restoreVerifyStoppedStep)
		check.Attempt, check.CompletedAt = attempt, &recorded
	}
}

// TestStoppedRestoreInspectionNeedsItsUnitCheck pins the same rules for a restore
// that has no start step to compare the unit with.
func TestStoppedRestoreInspectionNeedsItsUnitCheck(t *testing.T) {
	written := time.Now().UTC().Add(-time.Hour)
	limit := written.Add(60 * time.Second)
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *restoreR3Fixture)
		want   string
	}{
		{"stopped", func(*testing.T, *restoreR3Fixture) {}, ""},
		{"absent", restoreR3Output(restoreVerifyStoppedStep, "absent", "state"), ""},
		{"running", restoreR3Output(restoreVerifyStoppedStep, "running", "state"), unitNotSeenDown},
		{"another unit", restoreR3Output(restoreVerifyStoppedStep, json.RawMessage(restoreR3OtherUnit), "unit_ref"), unitNotSeenDown},
		{"another unit inspected before the write", restoreR3Input(restoreInspectRuntimeStep, json.RawMessage(restoreR3OtherUnit), "unit_ref"), unitNotSeenDown},
		{"recorded at the limit", restoreUnitCheckAnswered(1, limit, limit), ""},
		{"recorded past the limit", restoreUnitCheckAnswered(1, limit, limit.Add(time.Nanosecond)), unitSeenLate},
		{"recorded before the write ended", restoreUnitCheckAnswered(1, written, written.Add(-time.Nanosecond)), unitSeenLate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPlannedRestoreR3Fixture(t, restoreR3Replace)
			restoreR3CompleteAll(t, f)
			ageRestoreProof(t, f, written)
			tc.change(t, f)
			if got := restoreR3ErrText(restoreR3Check(f, restoreInspectStep)); got != tc.want {
				t.Errorf("inspection of the restore = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestRestoreInspectionNeedsItsUnitCheck pins which recorded checks let the
// restore go on, and that only those settle a start by a running unit.
func TestRestoreInspectionNeedsItsUnitCheck(t *testing.T) {
	const notSeenDown, late = unitNotSeenDown, unitSeenLate
	answered := restoreUnitCheckAnswered
	written := time.Now().UTC().Add(-time.Hour)
	limit := written.Add(60 * time.Second) // fixed, so that a changed window fails here
	output := func(value any, field string) func(*testing.T, *restoreR3Fixture) {
		return restoreR3Output(restoreVerifyStoppedStep, value, field)
	}
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *restoreR3Fixture)
		want   string
	}{
		{"stopped", func(*testing.T, *restoreR3Fixture) {}, ""},
		{"absent", output("absent", "state"), ""},
		{"running", output("running", "state"), notSeenDown},
		{"another unit", output(json.RawMessage(restoreR3OtherUnit), "unit_ref"), notSeenDown},
		{"another unit inspected before the write", restoreR3Input(restoreInspectRuntimeStep, json.RawMessage(restoreR3OtherUnit), "unit_ref"), notSeenDown},
		{"another unit to start", restoreR3Input(restoreStartStep, json.RawMessage(restoreR3OtherUnit), "unit_ref"), notSeenDown},
		{"not succeeded", restoreR3Status(restoreVerifyStoppedStep, protocolstate.StepFailed), notSeenDown},
		{"observed within the clock skew before its dispatch", answered(1, written.Add(-readinessClockSkew), written), ""},
		{"observed before that", answered(1, written.Add(-readinessClockSkew-time.Nanosecond), written), notSeenDown},
		{"repeated, but as old as the first attempt", answered(2, written, written.Add(readinessClockSkew+time.Nanosecond)), notSeenDown},
		{"first check at the limit", answered(1, limit, limit), ""},
		{"first check past the limit", answered(1, limit, limit.Add(time.Nanosecond)), late},
		{"repeated check at the limit", answered(2, limit, limit), ""},
		{"repeated check past the limit", answered(2, limit, limit.Add(time.Nanosecond)), late},
		{"observed early but recorded late", answered(1, written, limit.Add(time.Nanosecond)), late},
		{"recorded before the write ended", answered(1, written, written.Add(-time.Nanosecond)), late},
		{"no recorded reply", func(_ *testing.T, f *restoreR3Fixture) { f.step(restoreVerifyStoppedStep).CompletedAt = nil }, late},
		{"no recorded end of the write", func(_ *testing.T, f *restoreR3Fixture) { f.step(restoreApplyStep).CompletedAt = nil }, late},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newRestoreStartProbe(t)
			ageRestoreProof(t, p.restoreR3Fixture, written)
			tc.change(t, p.restoreR3Fixture)
			if got := restoreR3ErrText(restoreR3Check(p.restoreR3Fixture, restoreInspectStep)); got != tc.want {
				t.Errorf("inspection of the restore = %q, want %q", got, tc.want)
			}
			p.output["state"] = "running"
			if settled := p.reconcile(t).State == ResolutionCompleted; settled != (tc.want == "") {
				t.Errorf("a running unit settles the start = %t with %q", settled, tc.want)
			}
		})
	}
}

// TestOnlyAStepThatWasNeverSentIsRefusedForGood pins that these checks fail a
// restore only before the step they guard was sent. After that they hold it.
func TestOnlyAStepThatWasNeverSentIsRefusedForGood(t *testing.T) {
	for _, cause := range []error{errRestoreUnitNotDown, errRestoreUnitCheckLate, errRestoreUnitChanged, errRestoreStartUnverified} {
		for attempt, want := range []ResolutionState{ResolutionDefinitiveError, ResolutionNeedsOperator} {
			if cause == errRestoreStartUnverified {
				want = ResolutionNeedsOperator
			}
			step := store.OperationStep{StepID: restoreStartStep, Attempt: attempt}
			got, err := (&ServerRestoreWorkflow{}).HandlePreconditionFailure(t.Context(), store.OperationRecord{OperationID: interruptedRestoreID}, step, cause)
			if err != nil || got.State != want {
				t.Errorf("%q after %d attempts = %s, %v; want %s", cause, attempt, got.State, err, want)
			}
		}
	}
}
