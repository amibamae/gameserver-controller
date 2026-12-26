package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// These tests crash the controller in a restore's runtime start and pin what
// the restarted one does with the unit it then finds.

// startCrash crashes a restore in its unit start and restarts the controller,
// which then finds the unit in the given state.
func startCrash(t *testing.T, acted bool, unit string) *interruptedRestore {
	t.Helper()
	return newInterruptedRestore(t, true).crashInStart(t, acted, unit)
}

func (f *interruptedRestore) crashInStart(t *testing.T, acted bool, unit string) *interruptedRestore {
	t.Helper()
	f.crash(t, restoreStartStep, acted)
	f.world.unit = unit
	f.restart(t)
	return f
}

// checkStarted requires a finished restore whose start needed two attempts, on
// one write and as many starts as reached the adapter.
func (f *interruptedRestore) checkStarted(t *testing.T, starts int) {
	t.Helper()
	f.check(t, restoreStartStep, stoppedState{protocolstate.OperationSucceeded, protocolstate.StepSucceeded, 2, protocolstate.ServerReady, "known", ""})
	finished := f.record(t)
	for _, step := range finished.Steps {
		if step.StepID != restoreStartStep && step.Attempt != 1 {
			t.Errorf("%s ran %d times; only the start was interrupted", step.StepID, step.Attempt)
		}
	}
	f.checkProvenRuntime(t, finished)
	f.checkSent(t, 1, starts)
}

// checkStartFound requires a finished restore whose only start attempt was
// settled by finding the unit running, however many starts reached the adapter.
func (f *interruptedRestore) checkStartFound(t *testing.T, starts int) {
	t.Helper()
	f.check(t, restoreStartStep, stoppedState{protocolstate.OperationSucceeded, protocolstate.StepSucceeded, 1, protocolstate.ServerReady, "known", ""})
	f.checkProvenRuntime(t, f.record(t))
	f.checkSent(t, 1, starts)
}

// TestRestoreRepeatsAStartOnlyOfAUnitThatIsDown pins that the start is sent
// again when the unit is stopped or absent, whether or not it was sent before.
func TestRestoreRepeatsAStartOnlyOfAUnitThatIsDown(t *testing.T) {
	for _, unit := range []string{"stopped", "absent"} {
		t.Run(unit+"/before the call", func(t *testing.T) {
			t.Parallel()
			f := startCrash(t, false, unit)
			f.run(t)
			f.checkStarted(t, 1)
		})
		t.Run(unit+"/after the call", func(t *testing.T) {
			t.Parallel()
			f := startCrash(t, true, unit)
			f.run(t)
			f.checkStarted(t, 2)
		})
	}
}

// TestRestoreAcceptsAUnitThatRunsAfterACrashInItsStart pins that a running unit
// settles the start once it was seen down after the write: whoever started it,
// it loaded the restored world.
func TestRestoreAcceptsAUnitThatRunsAfterACrashInItsStart(t *testing.T) {
	for name, tc := range map[string]struct {
		acted  bool
		starts int
	}{"our own start": {true, 1}, "started by hand after the crash": {false, 0}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := startCrash(t, tc.acted, "running")
			f.run(t)
			f.checkStartFound(t, tc.starts)
		})
	}
}

// TestRestoreWaitsForAStartingUnit pins that a unit that is still starting
// decides nothing yet: the state it reaches does.
func TestRestoreWaitsForAStartingUnit(t *testing.T) {
	for unit, check := range map[string]func(*interruptedRestore, *testing.T){
		"stopped": func(f *interruptedRestore, t *testing.T) { f.checkStarted(t, 2) },
		"running": func(f *interruptedRestore, t *testing.T) { f.checkStartFound(t, 1) },
	} {
		t.Run("then "+unit, func(t *testing.T) {
			t.Parallel()
			f := startCrash(t, true, "starting")
			f.run(t)
			f.check(t, restoreStartStep, stoppedState{protocolstate.OperationWaiting, protocolstate.StepWaiting, 1, protocolstate.ServerStarting, "unknown", interruptedRestoreID})
			f.checkSent(t, 1, 1)
			f.world.unit = unit
			f.run(t)
			check(f, t)
		})
	}
}

const restoreUnitFailed = `{"category":"provider_failure","code":"core.execution.unit_failed","message":"The exact execution unit is confirmed failed after the restore tried to start it. The restored data was verified before that and may have changed since.","operation_id":"restore-e2e","recovery":{"action":"operator_review","operator_required":true},"retryable":false}`

// TestRestoreFailsWhenItsStartedUnitFailed pins that a failed unit ends the
// restore and releases a server that is failed, with its data unknown. A new
// restore writes only once the unit is no longer failed.
func TestRestoreFailsWhenItsStartedUnitFailed(t *testing.T) {
	for name, acted := range map[string]bool{"before the call": false, "after the call": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := startCrash(t, acted, "failed")
			failed := f.run(t)
			f.check(t, restoreStartStep, stoppedState{protocolstate.OperationFailed, protocolstate.StepFailed, 1, protocolstate.ServerFailed, "unknown", ""})
			if got := string(failed.Error); !equalJSON(json.RawMessage(got), json.RawMessage(restoreUnitFailed)) {
				t.Errorf("error = %s, want %s", got, restoreUnitFailed)
			}
			if server := restoreTestLogicalServer(t, f.restorePlanTestFixture); server.DataGenerationID != generationRestored {
				t.Errorf("data generation = %q, want %q", server.DataGenerationID, generationRestored)
			}
			f.checkNextRestoreNeedsAStop(t)
		})
	}
}

// checkNextRestoreNeedsAStop requires a later restore to write nothing until
// the unit is stopped, and to succeed then.
func (f *interruptedRestore) checkNextRestoreNeedsAStop(t *testing.T) {
	t.Helper()
	f.restart(t)
	refused := f.restoreAgain(t, "restore-while-"+f.world.unit, 90)
	if code := errorCode(refused.Error); code != "core.restore.runtime_unconfirmed" || f.sent("game.restore") != 1 {
		t.Errorf("restore while the unit is %s = %s with %d writes", f.world.unit, code, f.sent("game.restore"))
	}
	f.world.unit = "stopped"
	f.checkNextRestore(t)
}

// afterStep puts the unit into a state once the call of a step was answered.
func (f *interruptedRestore) afterStep(stepID, unit string) {
	f.world.after = func(answered string) {
		if answered == stepID {
			f.world.unit = unit
		}
	}
}

const (
	restoreUnitNotStopped = `{"category":"safety_blocked","code":"core.restore.runtime_not_stopped","message":"The exact target unit was not seen stopped after the restore write. A runtime from before the write may save its old data over the restored data. No runtime start was issued.","operation_id":"restore-e2e","recovery":{"action":"inspect_operation","operator_required":true},"retryable":false}`
	restoreUnitCheckOld   = `{"category":"safety_blocked","code":"core.restore.runtime_check_expired","message":"The exact target unit was seen stopped after the restore write, but too long ago to start it now. The restored data was verified. No runtime start was issued.","operation_id":"restore-e2e","recovery":{"action":"inspect_operation","operator_required":true},"retryable":false}`
)

// checkStartRefused requires a failed restore that never sent its start, and a
// released, failed server that names the restored generation.
func (f *interruptedRestore) checkStartRefused(t *testing.T, data, wantError string) {
	t.Helper()
	f.check(t, restoreStartStep, stoppedState{protocolstate.OperationFailed, protocolstate.StepPending, 0, protocolstate.ServerFailed, data, ""})
	if got := f.record(t).Error; !equalJSON(got, json.RawMessage(wantError)) {
		t.Errorf("error = %s, want %s", got, wantError)
	}
	if server := restoreTestLogicalServer(t, f.restorePlanTestFixture); server.DataGenerationID != generationRestored {
		t.Errorf("data generation = %q, want %q", server.DataGenerationID, generationRestored)
	}
	f.checkSent(t, 1, 0)
}

// TestRestoreNeverStartsAUnitNotSeenDownAfterTheWrite pins that a unit which is
// not down after the write ends the restore, and that the next one waits until
// someone has stopped it.
func TestRestoreNeverStartsAUnitNotSeenDownAfterTheWrite(t *testing.T) {
	for _, unit := range []string{"running", "starting", "stopping", "failed", "unknown"} {
		t.Run(unit, func(t *testing.T) {
			t.Parallel()
			f := newInterruptedRestore(t, true)
			f.afterStep(restoreApplyStep, unit)
			f.run(t)
			f.checkStartRefused(t, "unknown", restoreUnitNotStopped)
			f.world.after = nil
			f.checkNextRestoreNeedsAStop(t)
		})
	}
}

// TestRepeatedUnitCheckDecidesTheFirstStart pins that only the answer of the
// repeated check counts, also when the interrupted one had seen the opposite.
func TestRepeatedUnitCheckDecidesTheFirstStart(t *testing.T) {
	for name, tc := range map[string]struct {
		first, repeated string
		check           func(*interruptedRestore, *testing.T)
	}{
		"started by hand during the outage": {"stopped", "running", func(f *interruptedRestore, t *testing.T) {
			f.checkStartRefused(t, "unknown", restoreUnitNotStopped)
		}},
		"stopped during the outage": {"running", "stopped", func(f *interruptedRestore, t *testing.T) {
			f.checkRestored(t, restoreReadPlans[0], restoreVerifyStoppedStep)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newInterruptedRestore(t, true)
			f.afterStep(restoreApplyStep, tc.first)
			f.crash(t, restoreVerifyStoppedStep, true)
			f.world.unit = tc.repeated
			f.restart(t)
			f.run(t)
			tc.check(f, t)
		})
	}
}

// TestRestoreNeedsARecentUnitCheckForItsFirstStart pins that an expired check
// sends no start, and that the data it proved stays known.
func TestRestoreNeedsARecentUnitCheckForItsFirstStart(t *testing.T) {
	t.Parallel()
	f := newInterruptedRestore(t, true)
	f.world.after = func(answered string) {
		if answered == restoreVerifyStoppedStep {
			f.workflow.assertionTTL = 0 // no observation is recent any more
		}
	}
	f.run(t)
	f.checkStartRefused(t, "known", restoreUnitCheckOld)
}

// TestStoredPlanWithoutAUnitCheckKeepsItsBehaviour pins a plan from before the
// check existed: a running unit never settles its start, and nothing that such
// a plan did before is refused now.
func TestStoredPlanWithoutAUnitCheckKeepsItsBehaviour(t *testing.T) {
	older := func(t *testing.T) *interruptedRestore {
		f := newInterruptedRestoreWithout(t, true, restoreVerifyStoppedStep)
		if step := operationStep(f.record(t), restoreVerifyStoppedStep); step.StepID != "" {
			t.Fatal("the stored plan has the unit check")
		}
		return f
	}
	for name, acted := range map[string]bool{"running, never started": false, "running, started": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := older(t).crashInStart(t, acted, "running")
			f.run(t)
			f.checkChangeHeld(t, restoreChanges[1], acted)
		})
	}
	t.Run("stopped again", func(t *testing.T) {
		t.Parallel()
		f := older(t).crashInStart(t, true, "stopped")
		f.run(t)
		f.checkStarted(t, 2)
	})
	// Such a plan cannot tell that the unit already ran since the write.
	for name, unit := range map[string]string{"first start": "stopped", "first start of a running unit": "running"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := older(t)
			f.afterStep(restoreApplyStep, unit)
			f.run(t)
			f.checkStartFound(t, 1)
		})
	}
}

// TestRestoreStartHoldsAfterItsLastAttempt pins the attempt limit, which also
// applies to a start that never reached its adapter.
func TestRestoreStartHoldsAfterItsLastAttempt(t *testing.T) {
	t.Parallel()
	f := newInterruptedRestore(t, true)
	for attempt := 1; attempt <= 3; attempt++ {
		f.crash(t, restoreStartStep, false)
		f.check(t, restoreStartStep, stoppedState{protocolstate.OperationRunning, protocolstate.StepRunning, attempt, protocolstate.ServerStarting, "unknown", interruptedRestoreID})
		f.restart(t)
	}
	f.run(t)
	f.check(t, restoreStartStep, stoppedState{protocolstate.OperationNeedsOperator, protocolstate.StepOutcomeUnknown, 3, protocolstate.ServerStarting, "unknown", interruptedRestoreID})
	if code := errorCode(f.record(t).Error); code != "core.operation.retry_limit" {
		t.Errorf("hold code = %s", code)
	}
	f.checkSent(t, 1, 0)
}

// TestRestoreSettlesAStartAfterACrashInItsInspection pins that a crash while
// the unit is inspected uses no attempt and changes nothing.
func TestRestoreSettlesAStartAfterACrashInItsInspection(t *testing.T) {
	t.Parallel()
	f := startCrash(t, false, "stopped")
	f.workflow.adapters = f.replies
	f.crash(t, restoreStartStep, true)
	f.check(t, restoreStartStep, stoppedState{protocolstate.OperationReconciling, protocolstate.StepOutcomeUnknown, 1, protocolstate.ServerStarting, "unknown", interruptedRestoreID})
	f.checkSent(t, 1, 0)
	f.restart(t)
	f.run(t)
	f.checkStarted(t, 1)
}

// restoreStartProbe is a planned restore whose start has no recorded outcome,
// and the reply to the inspection that settles it.
type restoreStartProbe struct {
	*restoreR3Fixture
	ctx    context.Context
	output map[string]any
	err    error
}

func newRestoreStartProbe(t *testing.T) *restoreStartProbe {
	t.Helper()
	f := newPlannedRestoreR3Fixture(t, restoreR3ReplaceStart)
	restoreR3CompleteThrough(t, f, restoreStartStep)
	start := f.step(restoreStartStep)
	start.Attempt, start.Status = 1, protocolstate.StepOutcomeUnknown
	return &restoreStartProbe{restoreR3Fixture: f, ctx: context.Background(),
		output: map[string]any{"unit_ref": json.RawMessage(restoreR3Unit), "state": "stopped", "observed_at": restoreR3Now()}}
}

func (p *restoreStartProbe) reconcile(t *testing.T) Resolution {
	t.Helper()
	output := restoreR3JSON(t, p.output)
	p.adapters.reply = func(request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
		return adapter.InvokeResponse{JSONRPC: "2.0", ID: request.ID, Result: adapter.InvokeResult{Outcome: adapter.OutcomeCompleted, Output: output}}, p.err
	}
	resolution, err := p.workflow.Reconcile(p.ctx, p.operation, *p.step(restoreStartStep))
	if err != nil {
		t.Fatal(err)
	}
	return resolution
}

// TestRestoreStartNeedsACurrentInspectionOfItsUnit pins that a start is settled
// only by a current answer about the exact unit. Anything else is held.
func TestRestoreStartNeedsACurrentInspectionOfItsUnit(t *testing.T) {
	observed := func(age time.Duration) func(*restoreStartProbe) {
		return func(p *restoreStartProbe) {
			p.output["observed_at"] = time.Now().UTC().Add(-age).Format(time.RFC3339Nano)
		}
	}
	for _, tc := range []struct {
		name   string
		change func(*restoreStartProbe)
		want   ResolutionState
		calls  int
	}{
		{"stopped", func(*restoreStartProbe) {}, ResolutionSafeToRetry, 1},
		{"stopped, within the clock skew", observed(readinessClockSkew - 5*time.Second), ResolutionSafeToRetry, 1},
		{"stopped, but an old observation", observed(readinessClockSkew + time.Second), ResolutionNeedsOperator, 1},
		{"stopped, but observed in the future", observed(-time.Hour), ResolutionNeedsOperator, 1},
		{"stopping", func(p *restoreStartProbe) { p.output["state"] = "stopping" }, ResolutionNeedsOperator, 1},
		{"unknown", func(p *restoreStartProbe) { p.output["state"] = "unknown" }, ResolutionNeedsOperator, 1},
		{"another unit", func(p *restoreStartProbe) { p.output["unit_ref"] = json.RawMessage(restoreR3OtherUnit) }, ResolutionNeedsOperator, 1},
		{"invalid output", func(p *restoreStartProbe) { delete(p.output, "state") }, ResolutionNeedsOperator, 1},
		{"failed inspection", func(p *restoreStartProbe) { p.err = errors.New("unreachable") }, ResolutionNeedsOperator, 1},
		{"ended run", func(p *restoreStartProbe) {
			ended, end := context.WithCancel(p.ctx)
			end()
			p.ctx = ended
		}, ResolutionNeedsOperator, 0},
		{"inspection planned on another adapter", func(p *restoreStartProbe) {
			other := p.adapters.descriptors["execution.fake"]
			other.AdapterID = "execution.other"
			p.adapters.descriptors[other.AdapterID] = other
			p.step(restoreVerifyRuntimeStep).AdapterID = other.AdapterID
		}, ResolutionNeedsOperator, 0},
		{"another operation type", func(p *restoreStartProbe) { p.operation.OperationType = "server.start" }, ResolutionNeedsOperator, 0},
		{"another capability", func(p *restoreStartProbe) { p.step(restoreStartStep).CapabilityName = "execution.unit.restart" }, ResolutionNeedsOperator, 0},
		{"no workflow", func(p *restoreStartProbe) { p.workflow = nil }, ResolutionNeedsOperator, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newRestoreStartProbe(t)
			tc.change(p)
			if got := p.reconcile(t); got.State != tc.want || len(got.Output) != 0 || len(got.Error) != 0 {
				t.Errorf("resolution = %+v, want only %s", got, tc.want)
			}
			if calls := len(p.adapters.calls); calls != tc.calls {
				t.Errorf("inspections = %d, want %d", calls, tc.calls)
			}
		})
	}
}

// TestRestoreStartReconcileKeepsTheExternalReference pins that every answer
// carries the reference of an accepted start on.
func TestRestoreStartReconcileKeepsTheExternalReference(t *testing.T) {
	const reference = `{"adapter_id":"execution.fake","environment_id":"staging","resource_kind":"unit-operation","external_id":"start-1"}`
	for state, want := range map[string]ResolutionState{"stopped": ResolutionSafeToRetry, "starting": ResolutionPending,
		"failed": ResolutionDefinitiveError, "unknown": ResolutionNeedsOperator, "running": ResolutionCompleted} {
		p := newRestoreStartProbe(t)
		p.step(restoreStartStep).ExternalOperationRef = json.RawMessage(reference)
		p.output["state"] = state
		if got := p.reconcile(t); got.State != want || string(got.ExternalOperationRef) != reference {
			t.Errorf("%s = %+v, want %s with the reference", state, got, want)
		}
	}
}

// TestRestoreStartRequiresItsLifecycleState pins the one server state of a
// first and of a repeated start.
func TestRestoreStartRequiresItsLifecycleState(t *testing.T) {
	checkRepeatRefusal(t, restoreStartStep, "runtime start requires an explicitly requested and verified restore", 0,
		[]protocolstate.ServerState{protocolstate.ServerRestoring})
	for _, attempt := range []int{1, 2} {
		checkRepeatRefusal(t, restoreStartStep, `repeated restore step "start-runtime" requires the server to be starting`, attempt,
			[]protocolstate.ServerState{protocolstate.ServerStarting})
	}
}

// TestRepeatedRestoreStartNeedsItsEvidence pins that a repeated start checks
// the plan and the restored data again, and that the age of the proof does not
// matter: the controller may have been down for days.
func TestRepeatedRestoreStartNeedsItsEvidence(t *testing.T) {
	const unverified = "runtime start requires an explicitly requested and verified restore"
	const notSeenDown = "runtime start requires the exact unit to be seen stopped after the restore write"
	longAgo := time.Now().UTC().Add(-72 * time.Hour)
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *restoreR3Fixture)
		want   string
	}{
		{"unchanged", func(*testing.T, *restoreR3Fixture) {}, ""},
		{"proven days ago", func(t *testing.T, f *restoreR3Fixture) { ageRestoreProof(t, f, longAgo) }, ""},
		{"unit seen down days ago", func(t *testing.T, f *restoreR3Fixture) { ageUnitCheck(t, f, longAgo) }, ""},
		{"unit seen running", restoreR3Output(restoreVerifyStoppedStep, "running", "state"), notSeenDown},
		{"profile names another unit", func(_ *testing.T, f *restoreR3Fixture) {
			f.profiles.profile.UnitRef = json.RawMessage(restoreR3OtherUnit)
		}, "a repeated runtime start requires the exact unit of the trusted restore profile"},
		{"restore not proven", restoreR3Status(restoreInspectStep, protocolstate.StepFailed), unverified},
		{"start not requested", func(_ *testing.T, f *restoreR3Fixture) {
			f.operation.RequestSnapshot = store.RequestSnapshot{OperationType: "server.restore", Parameters: json.RawMessage(restoreR3Replace)}
		}, unverified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newRestoreStartProbe(t)
			p.server().LifecycleState = protocolstate.ServerStarting
			tc.change(t, p.restoreR3Fixture)
			if got := restoreR3ErrText(restoreR3Check(p.restoreR3Fixture, restoreStartStep)); got != tc.want {
				t.Errorf("repeated start = %q, want %q", got, tc.want)
			}
		})
	}
}

// ageRestoreProof moves the inspection that proved the restore to at.
func ageRestoreProof(t *testing.T, f *restoreR3Fixture, at time.Time) {
	t.Helper()
	observed := at.Format(time.RFC3339Nano)
	restoreR3Output(restoreInspectStep, observed, "observed_at")(t, f)
	restoreR3Output(restoreInspectStep, []any{map[string]any{"check_id": "world.loaded", "result": "pass", "observed_at": observed}}, "validation_checks")(t, f)
	step := f.step(restoreInspectStep)
	step.StartedAt, step.CompletedAt = &at, &at
}

// ageUnitCheck moves the check that saw the unit down to at.
func ageUnitCheck(t *testing.T, f *restoreR3Fixture, at time.Time) {
	t.Helper()
	restoreR3Output(restoreVerifyStoppedStep, at.Format(time.RFC3339Nano), "observed_at")(t, f)
	step := f.step(restoreVerifyStoppedStep)
	step.StartedAt, step.CompletedAt = &at, &at
}

// TestRestoreStartNeedsItsUnitCheck pins which recorded checks allow the first
// start, and which of them settle a start by a running unit.
func TestRestoreStartNeedsItsUnitCheck(t *testing.T) {
	const notSeenDown = "runtime start requires the exact unit to be seen stopped after the restore write"
	const tooOld = "runtime start requires a recent check that the exact unit is stopped"
	now := time.Now().UTC()
	early := now.Add(-readinessClockSkew - time.Second)
	repeated := func(t *testing.T, f *restoreR3Fixture) {
		f.step(restoreVerifyStoppedStep).Attempt = 2
		f.step(restoreVerifyStoppedStep).StartedAt = &early
		restoreR3Output(restoreVerifyStoppedStep, early.Format(time.RFC3339Nano), "observed_at")(t, f)
	}
	for _, tc := range []struct {
		name    string
		change  func(*testing.T, *restoreR3Fixture)
		first   string
		settles bool
	}{
		{"stopped", func(*testing.T, *restoreR3Fixture) {}, "", true},
		{"absent", restoreR3Output(restoreVerifyStoppedStep, "absent", "state"), "", true},
		{"seen down long ago", func(t *testing.T, f *restoreR3Fixture) { ageUnitCheck(t, f, now.Add(-time.Hour)) }, tooOld, true},
		{"running", restoreR3Output(restoreVerifyStoppedStep, "running", "state"), notSeenDown, false},
		{"another unit", restoreR3Output(restoreVerifyStoppedStep, json.RawMessage(restoreR3OtherUnit), "unit_ref"), notSeenDown, false},
		{"not succeeded", restoreR3Status(restoreVerifyStoppedStep, protocolstate.StepFailed), notSeenDown, false},
		{"observed before its dispatch", restoreR3Output(restoreVerifyStoppedStep, now.Add(-time.Hour).Format(time.RFC3339Nano), "observed_at"), notSeenDown, false},
		{"repeated, but as old as the first attempt", repeated, notSeenDown, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newRestoreStartProbe(t)
			check := p.step(restoreVerifyStoppedStep)
			check.Attempt, check.StartedAt, check.CompletedAt = 1, &now, &now
			tc.change(t, p.restoreR3Fixture)
			p.output["state"] = "running"
			if settled := p.reconcile(t).State == ResolutionCompleted; settled != tc.settles {
				t.Errorf("a running unit settles the start = %t, want %t", settled, tc.settles)
			}
			p.step(restoreStartStep).Attempt = 0
			if got := restoreR3ErrText(restoreR3Check(p.restoreR3Fixture, restoreStartStep)); got != tc.first {
				t.Errorf("first start = %q, want %q", got, tc.first)
			}
		})
	}
}

// TestOnlyAFirstStartIsRefusedForGood pins that the unit check fails a restore
// only at a start that was never sent.
func TestOnlyAFirstStartIsRefusedForGood(t *testing.T) {
	for _, cause := range []error{errRestoreUnitNotDown, errRestoreUnitCheckOld} {
		for _, tc := range []struct {
			step store.OperationStep
			want ResolutionState
		}{
			{store.OperationStep{StepID: restoreStartStep}, ResolutionDefinitiveError},
			{store.OperationStep{StepID: restoreStartStep, Attempt: 1}, ResolutionNeedsOperator},
			{store.OperationStep{StepID: restoreVerifyRuntimeStep}, ResolutionNeedsOperator},
		} {
			got, err := (&ServerRestoreWorkflow{}).HandlePreconditionFailure(t.Context(), store.OperationRecord{OperationID: interruptedRestoreID}, tc.step, cause)
			if err != nil || got.State != tc.want {
				t.Errorf("%s after %d attempts with %q = %s, %v; want %s", tc.step.StepID, tc.step.Attempt, cause, got.State, err, tc.want)
			}
		}
	}
}
