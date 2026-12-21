package controllerruntime_test

import (
	"fmt"
	"net/http"
	"slices"

	runtime "github.com/amibamae/gameserver-controller/internal/controllerruntime"
)

// outageWakeCalls are the wake calls an outage refuses, the next one in each
// round of scenarios: the provider's VM create, the game server's restore
// and the unit start on the host.
var outageWakeCalls = []string{"hosting.instance.create", "game.restore", "execution.unit.start"}

func outageWakeCall(round int) string {
	return outageWakeCalls[round%len(outageWakeCalls)]
}

// scenarioDependencyOutage wakes while one dependency refuses its call
// before the call takes effect, as during a provider, game server or host
// outage. The controller cannot tell a refused call that changes something
// from one whose reply was lost, and reconciling it proves nothing while the
// outage lasts, so the wake must wait for an operator at exactly that call
// with the server locked, and keep waiting after the outage ends: a later
// join is refused and gets no second operation.
func scenarioDependencyOutage(w *wakeTrial) {
	w.open(false)
	refused := outageWakeCall(w.round)
	w.record.Detail = "refused " + refused
	w.fixture.RefuseCalls(w.t, refused)
	record := w.settle(w.accept("join-a"))
	w.fixture.EndRefusals(w.t)
	if err := outageRefusalsProved(refused, w.fixture.Refusals(w.t), w.fixture.ExecutionCalls(w.t)); err != nil {
		w.violate("outage_reached", "%v", err)
	}
	w.expect(record, outcomeSafeRefusal)
	if err := heldAtKilledCall(record, w.fixture.LockOwner(w.t, w.h.controller), refused, runtime.ManagementReferenceWakeCalls()); err != nil {
		w.violate("expected_outcome", "%v", err)
	}
	if code, want := referenceProtocolErrorCode(w.t, record.Error), outageHoldCode(refused); code != want {
		w.violate("expected_outcome", "the wake was held with %s, want %s", code, want)
	}
	response := w.h.send(w.t, w.submission("join-b", w.backup))
	w.during("one_operation_per_wake", func() {
		assertReferenceProblem(w.t, response, http.StatusConflict, "core.operation.conflict")
	})
}

// outageHoldCode is why the wake is held: reconciliation finds no proof that
// a refused create or restore took effect, and a refused unit start, started
// once more after an inspection found the unit stopped, reaches its attempt
// limit. That limit is two attempts because the reference configuration sets
// retry_limit: 1; a larger limit would retry the start again first.
func outageHoldCode(refused string) string {
	if refused == unitStartCall {
		return "core.operation.retry_limit"
	}
	return "core.reconciliation.operator_required"
}

// outageInspection is the one call allowed between two refused unit starts.
var outageInspection = []string{"execution.unit.inspect"}

// outageRefusalsProved checks that the wake dispatched the refused call once.
// A retry during the outage would be refused again, so it shows among the
// refusals and not in the adapters' call log. Only the unit start may be
// dispatched twice, and only after an inspection found the unit stopped: the
// proved restart that provedRestart allows a lost start.
func outageRefusalsProved(refused string, refusals []runtime.ManagementReferenceRefusal, executionCalls []string) error {
	if len(refusals) == 1 && refusals[0].Capability == refused {
		return nil
	}
	want := "once"
	if refused == unitStartCall {
		if inspectedBetween(refusals, executionCalls) {
			return nil
		}
		want = "once, or twice with one unit inspection between"
	}
	return fmt.Errorf("%s was refused %d times, want %s", refused, len(refusals), want)
}

// inspectedBetween reports two refusals with exactly one unit inspection
// between them among the execution adapter's calls.
func inspectedBetween(refusals []runtime.ManagementReferenceRefusal, executionCalls []string) bool {
	if len(refusals) != 2 {
		return false
	}
	first, second := refusals[0].CallsBefore, refusals[1].CallsBefore
	if first > second || second > len(executionCalls) {
		return false
	}
	return slices.Equal(executionCalls[first:second], outageInspection)
}
