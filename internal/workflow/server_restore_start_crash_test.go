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
	f := newInterruptedRestore(t, true)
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

// TestRestoreRepeatsAStartOnlyOfAUnitThatIsDown pins that the start is sent
// again when the unit is stopped or absent, whether or not it was sent before.
func TestRestoreRepeatsAStartOnlyOfAUnitThatIsDown(t *testing.T) {
	for _, unit := range []string{"stopped", "absent"} {
		t.Run(unit+"/before the call", func(t *testing.T) {
			f := startCrash(t, false, unit)
			f.run(t)
			f.checkStarted(t, 1)
		})
		t.Run(unit+"/after the call", func(t *testing.T) {
			f := startCrash(t, true, unit)
			f.run(t)
			f.checkStarted(t, 2)
		})
	}
}

// TestRestoreHoldsARunningUnitItCannotAttribute pins that a running unit is
// never taken for the start that was cut short. A process from before the write
// holds the old world, and the controller sees the same in all three cases.
func TestRestoreHoldsARunningUnitItCannotAttribute(t *testing.T) {
	start := restoreChanges[1]
	t.Run("the start took effect", func(t *testing.T) {
		f := startCrash(t, true, "running")
		f.run(t)
		f.checkChangeHeld(t, start, true)
	})
	t.Run("the unit was started by hand after the crash", func(t *testing.T) {
		f := startCrash(t, false, "running")
		f.run(t)
		f.checkChangeHeld(t, start, false)
	})
	t.Run("the unit has run since the write", func(t *testing.T) {
		f := newInterruptedRestore(t, true)
		f.crash(t, restoreInspectStep, false)
		f.world.unit = "running"
		f.restart(t)
		f.crash(t, restoreStartStep, false)
		f.restart(t)
		f.run(t)
		f.checkChangeHeld(t, start, false)
	})
}

// TestRestoreWaitsForAStartingUnit pins that a unit that is still starting
// decides nothing yet: the state it reaches does.
func TestRestoreWaitsForAStartingUnit(t *testing.T) {
	waiting := func(t *testing.T) *interruptedRestore {
		f := startCrash(t, true, "starting")
		f.run(t)
		f.check(t, restoreStartStep, stoppedState{protocolstate.OperationWaiting, protocolstate.StepWaiting, 1, protocolstate.ServerStarting, "unknown", interruptedRestoreID})
		f.checkSent(t, 1, 1)
		return f
	}
	t.Run("then stopped", func(t *testing.T) {
		f := waiting(t)
		f.world.unit = "stopped"
		f.run(t)
		f.checkStarted(t, 2)
	})
	t.Run("then running", func(t *testing.T) {
		f := waiting(t)
		f.world.unit = "running"
		f.run(t)
		held := stoppedState{protocolstate.OperationNeedsOperator, protocolstate.StepWaiting, 1, protocolstate.ServerStarting, "unknown", interruptedRestoreID}
		f.check(t, restoreStartStep, held)
		f.checkSent(t, 1, 1)
	})
}

const restoreUnitFailed = `{"category":"provider_failure","code":"core.execution.unit_failed","message":"The exact execution unit is confirmed failed after the restore tried to start it. The restored data was verified before that and may have changed since.","operation_id":"restore-e2e","recovery":{"action":"operator_review","operator_required":true},"retryable":false}`

// TestRestoreFailsWhenItsStartedUnitFailed pins that a failed unit ends the
// restore and releases a server that is failed, with its data unknown. A new
// restore writes only once the unit is no longer failed.
func TestRestoreFailsWhenItsStartedUnitFailed(t *testing.T) {
	for name, acted := range map[string]bool{"before the call": false, "after the call": true} {
		t.Run(name, func(t *testing.T) {
			f := startCrash(t, acted, "failed")
			failed := f.run(t)
			f.check(t, restoreStartStep, stoppedState{protocolstate.OperationFailed, protocolstate.StepFailed, 1, protocolstate.ServerFailed, "unknown", ""})
			if got := string(failed.Error); !equalJSON(json.RawMessage(got), json.RawMessage(restoreUnitFailed)) {
				t.Errorf("error = %s, want %s", got, restoreUnitFailed)
			}
			if server := restoreTestLogicalServer(t, f.restorePlanTestFixture); server.DataGenerationID != generationRestored {
				t.Errorf("data generation = %q, want %q", server.DataGenerationID, generationRestored)
			}
			f.restart(t)
			refused := f.restoreAgain(t, "restore-while-failed", 90)
			if code := errorCode(refused.Error); code != "core.restore.runtime_unconfirmed" || f.sent("game.restore") != 1 {
				t.Errorf("restore while the unit is failed = %s with %d writes", code, f.sent("game.restore"))
			}
			f.world.unit = "stopped"
			f.checkNextRestore(t)
		})
	}
}

// TestRestoreStartHoldsAfterItsLastAttempt pins the attempt limit, which also
// applies to a start that never reached its adapter.
func TestRestoreStartHoldsAfterItsLastAttempt(t *testing.T) {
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
		{"running", func(p *restoreStartProbe) { p.output["state"], p.output["runtime_id"] = "running", "runtime-1" }, ResolutionNeedsOperator, 1},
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
		"failed": ResolutionDefinitiveError, "unknown": ResolutionNeedsOperator, "running": ResolutionNeedsOperator} {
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
	longAgo := time.Now().UTC().Add(-72 * time.Hour)
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *restoreR3Fixture)
		want   string
	}{
		{"unchanged", func(*testing.T, *restoreR3Fixture) {}, ""},
		{"proven days ago", func(t *testing.T, f *restoreR3Fixture) { ageRestoreProof(t, f, longAgo) }, ""},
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
