package controllerruntime_test

import (
	"net/http"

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
// from one whose reply was lost, so the wake must wait for an operator at
// exactly that call with the server locked, and keep waiting after the
// outage ends: a later join is refused and gets no second operation.
func scenarioDependencyOutage(w *wakeTrial) {
	w.open(false)
	refused := outageWakeCall(w.round)
	w.record.Detail = "refused " + refused
	w.fixture.RefuseCalls(w.t, refused)
	record := w.settle(w.accept("join-a"))
	w.fixture.EndRefusals(w.t)
	if w.fixture.RefusedCalls(w.t) == 0 {
		w.violate("outage_reached", "no %s call was refused", refused)
	}
	w.expect(record, outcomeSafeRefusal)
	if err := heldAtKilledCall(record, w.fixture.LockOwner(w.t, w.h.controller), refused, runtime.ManagementReferenceWakeCalls()); err != nil {
		w.violate("expected_outcome", "%v", err)
	}
	response := w.h.send(w.t, w.submission("join-b", w.backup))
	w.during("one_operation_per_wake", func() {
		assertReferenceProblem(w.t, response, http.StatusConflict, "core.operation.conflict")
	})
}
