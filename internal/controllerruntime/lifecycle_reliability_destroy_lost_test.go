package controllerruntime_test

import (
	"fmt"
	"maps"
	"net/http"

	runtime "github.com/amibamae/gameserver-controller/internal/controllerruntime"
)

const (
	destroyCall         = "hosting.instance.destroy"
	inspectInstanceCall = "hosting.instance.inspect"
)

// scenarioDestroyReplyLost loses the provider's destroy reply after the VM is
// gone, and a returning player joins before the controller knows. That join
// must be refused without an adapter call. In odd rounds the controller is
// also closed while the reply is outstanding, built again over the same
// store, and the client resends the destroy. Either way the destroy must be
// proved by an inspection, not repeated, and the player's next join must wake
// the server from its backup.
func scenarioDestroyReplyLost(w *wakeTrial) {
	w.openBackedUp(false)
	destroy := approvedReferenceDestroy(w.t, w.h, w.backup)
	w.fixture.HoldReply(w.t, destroyCall)
	id := acceptedProvisionID(w.t, w.h.send(w.t, destroy))
	w.fixture.WaitHeldReply(w.t, w.h.ctx)
	held := w.fixture.CapabilityCounts(w.t)
	w.refuseJoinWhileDestroying(held)
	if replyLostRestarts(w.round) {
		w.record.Detail = "destroy reply lost across a restart"
		w.restartAfter(func() { w.fixture.ReleaseHeldReply(w.t) })
		w.record.Retries++
		if again := acceptedProvisionID(w.t, w.h.send(w.t, destroy)); again != id {
			w.violate("expected_outcome", "the resent destroy accepted operation %s, want %s", again, id)
		}
	} else {
		w.record.Detail = "destroy reply lost while running"
		w.fixture.ReleaseHeldReply(w.t)
	}
	w.during("expected_outcome", func() {
		runtime.WaitManagementReferenceOperation(w.t, w.h.ctx, w.h.controller, id)
	})
	w.destroyed()
	if err := lostDestroyProved(held, w.before); err != nil {
		w.violate("expected_outcome", "%v", err)
	}
	w.record.Retries++
	w.expect(w.settle(w.accept("wake")), outcomeSuccess)
}

// refuseJoinWhileDestroying sends the join that later wakes the server while
// its destroy is unsettled. calls are the adapter calls made before it.
func (w *wakeTrial) refuseJoinWhileDestroying(calls map[string]int) {
	response := w.h.send(w.t, w.submission("wake", w.backup))
	w.during("one_operation_per_wake", func() {
		assertReferenceProblem(w.t, response, http.StatusConflict, "core.operation.conflict")
	})
	if after := w.fixture.CapabilityCounts(w.t); !maps.Equal(after, calls) {
		w.violate("no_start_from_bad_evidence", "a join during the destroy called adapters: %v -> %v", calls, after)
	}
}

// lostDestroyProved compares the adapter calls made up to the lost reply with
// those made once the destroy had settled. The VM must have been destroyed
// once and inspected twice after the loss: once to settle the lost reply, and
// once by the destroy's own last step.
func lostDestroyProved(held, settled map[string]int) error {
	if destroys := settled[destroyCall]; destroys != 1 {
		return fmt.Errorf("the VM was destroyed %d times, want once", destroys)
	}
	if inspections := settled[inspectInstanceCall] - held[inspectInstanceCall]; inspections != 2 {
		return fmt.Errorf("the VM was inspected %d times after the lost destroy reply, want 2", inspections)
	}
	return nil
}
