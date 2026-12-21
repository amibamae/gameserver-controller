package controllerruntime_test

import "fmt"

const (
	createCall = "hosting.instance.create"
	lookupCall = "hosting.instance.find_by_resource_key"
)

// createReplyLostRestarts reports whether the controller is closed while
// the lost create reply is outstanding and built again over the same store.
// Rounds alternate, so a run of two or more rounds covers both.
func createReplyLostRestarts(round int) bool {
	return round%2 == 1
}

// scenarioCreateReplyLost loses the provider's create reply after the VM
// exists. In odd rounds the controller is closed while the reply is
// outstanding, built again over the same store, and the client resends the
// wake. Either way the wake must find that VM by its resource key and become
// ready from the backup without a second create; the one-instance and
// restore invariants check the rest.
func scenarioCreateReplyLost(w *wakeTrial) {
	w.open(false)
	w.fixture.HoldReply(w.t, createCall)
	id := w.accept("wake")
	w.fixture.WaitHeldReply(w.t, w.h.ctx)
	if createReplyLostRestarts(w.round) {
		w.record.Detail = "reply lost across a restart"
		w.restartAfter(func() { w.fixture.ReleaseHeldReply(w.t) })
		w.replay("wake", id)
	} else {
		w.record.Detail = "reply lost while running"
		w.fixture.ReleaseHeldReply(w.t)
	}
	w.expect(w.settle(id), outcomeSuccess)
	calls := w.fixture.CapabilityCounts(w.t)
	if err := lostCreateLookedUpOnce(calls[lookupCall] - w.before[lookupCall]); err != nil {
		w.violate("expected_outcome", "%v", err)
	}
}

// lostCreateLookedUpOnce checks that the wake looked the VM up by its
// resource key exactly once: a wake that never looked did not reconcile the
// lost reply, and one that looked again repeated a settled step.
func lostCreateLookedUpOnce(lookups int) error {
	if lookups == 1 {
		return nil
	}
	return fmt.Errorf("the lost create was looked up %d times, want once", lookups)
}
