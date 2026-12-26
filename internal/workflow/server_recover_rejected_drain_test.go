package workflow

import (
	"context"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const (
	recoverDrainCapability = "integration.proxy.backend.drain"
	recoverRejectedMessage = "The proxy rejected the backend drain; no game save or restart was issued."
)

// recoverStartStates are the two states a recovery may start from, with the
// transitions a rejected drain adds to each.
var recoverStartStates = []struct {
	name     string
	degraded bool
	rejected []protocolstate.ServerState
}{
	{"starts ready", false, []protocolstate.ServerState{protocolstate.ServerDegraded}},
	{"starts degraded", true, nil},
}

// newRejectedDrainFixture builds a recovery whose first drain the proxy
// rejects, for a server that starts ready or degraded. It returns how many
// lifecycle events the server had before the recovery.
func newRejectedDrainFixture(t *testing.T, degraded bool) (*recoverFixture, int) {
	t.Helper()
	f := newRecoverFixture(t)
	if degraded {
		seedLifecycleTransitions(t, f.store, f.schemas.ProtocolVersion(), "earlier-degrade", protocolstate.ServerDegraded)
	}
	f.script(t, f.proxy, recoverDrainCapability, recoverProxyReply("rejected", "registered", "routable"))
	return f, len(f.server(t).LifecycleEvents)
}

// requireStatesSince checks the exact states entered after the first from
// events, and that each transition is in the protocol table.
func requireStatesSince(t *testing.T, f *recoverFixture, from int, want []protocolstate.ServerState) {
	t.Helper()
	var got []protocolstate.ServerState
	for _, event := range f.server(t).LifecycleEvents[from:] {
		if !protocolstate.CanTransitionServer(event.FromState, event.ToState) {
			t.Fatalf("illegal transition %s -> %s", event.FromState, event.ToState)
		}
		got = append(got, event.ToState)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("states entered = %v, want %v", got, want)
	}
}

// requireNothingAfterDrain checks that exactly one drain was sent and that
// no save, restart, registration or hosting change followed it.
func requireNothingAfterDrain(t *testing.T, f *recoverFixture) {
	t.Helper()
	if got := f.log.count(recoverDrainCapability); got != 1 {
		t.Fatalf("drain calls = %d, want 1", got)
	}
	for _, capability := range []string{"game.save.request", "execution.unit.restart"} {
		if got := f.log.count(capability); got != 0 {
			t.Fatalf("%s calls = %d, want 0", capability, got)
		}
	}
	f.requireNotRegistered(t)
	f.requireNoHostingMutation(t)
}

func requireRejectedDrainFailure(t *testing.T, settled store.StoredOperation) {
	t.Helper()
	code, message := operationError(t, settled.Record.Error)
	if settled.Record.Status != protocolstate.OperationFailed || code != "core.safety.precondition_unmet" || message != recoverRejectedMessage {
		t.Fatalf("status/code/message = %s/%s/%q", settled.Record.Status, code, message)
	}
}

// TestServerRecoverRejectedDrainLeavesServerRecoverable ends a recovery on a
// rejected drain. The server ends degraded without passing through failed or
// ready again, and a second recovery is refused during the cooldown and
// succeeds after it.
func TestServerRecoverRejectedDrainLeavesServerRecoverable(t *testing.T) {
	for _, test := range recoverStartStates {
		t.Run(test.name, func(t *testing.T) {
			f, before := newRejectedDrainFixture(t, test.degraded)
			f.workflow.now = func() time.Time { return time.Now().Add(-11 * time.Minute) }
			requireRejectedDrainFailure(t, f.run(t))
			requireStatesSince(t, f, before, test.rejected)
			if state := f.server(t).LifecycleState; state != protocolstate.ServerDegraded {
				t.Fatalf("server state = %s, want degraded", state)
			}
			requireNothingAfterDrain(t, f)
			requireSecondRecovery(t, f)
		})
	}
}

// requireSecondRecovery runs another recovery against the store's real
// budget: refused inside the cooldown of the rejected one, accepted after.
func requireSecondRecovery(t *testing.T, f *recoverFixture) {
	t.Helper()
	f.operation = recoverOperationRecord(f.schemas.ProtocolVersion(), "second-recovery", 52)
	if _, err := f.workflow.BuildPlan(context.Background(), f.operation); !errors.Is(err, store.ErrRecoveryCooldown) {
		t.Fatalf("plan inside the cooldown = %v, want %v", err, store.ErrRecoveryCooldown)
	}
	f.workflow.now = time.Now
	f.scriptHappyPath(t)
	before := len(f.server(t).LifecycleEvents)
	steps, err := f.workflow.BuildPlan(context.Background(), f.operation)
	if err != nil {
		t.Fatalf("plan after the cooldown: %v", err)
	}
	f.operation.Steps = steps
	scopes := []string{store.LogicalServerLockScope(startTestEnvID, startTestServerID)}
	if _, _, err := f.store.AcceptOperation(f.operation, testProof(52), scopes); err != nil {
		t.Fatal(err)
	}
	settled, err := f.engine(t, f.store, f.workflow).Run(context.Background(), f.operation.OperationID)
	if err != nil || settled.Record.Status != protocolstate.OperationSucceeded {
		t.Fatalf("second recovery = %s, %v, %s", settled.Record.Status, err, settled.Record.Error)
	}
	requireStatesSince(t, f, before, []protocolstate.ServerState{
		protocolstate.ServerDraining, protocolstate.ServerStopping, protocolstate.ServerStopped,
		protocolstate.ServerStarting, protocolstate.ServerValidating, protocolstate.ServerReady,
	})
	attempts, err := f.store.RecoveryAttempts(startTestEnvID, startTestServerID)
	if err != nil || len(attempts) != 2 {
		t.Fatalf("recovery attempts = %#v, %v; want both recoveries", attempts, err)
	}
}

// TestServerRecoverRestartAfterRecordedRejection restarts the controller
// after the rejection was recorded and before the operation failed. The
// server is not ready in between, and the new controller finishes the
// failure without another drain.
func TestServerRecoverRestartAfterRecordedRejection(t *testing.T) {
	for _, test := range recoverStartStates {
		t.Run(test.name, func(t *testing.T) {
			f, before := newRejectedDrainFixture(t, test.degraded)
			accepted := f.accept(t)
			engine := f.engine(t, f.store, f.workflow)
			for operationStep(f.storedOperation(t), recoverDrainStep).Status != protocolstate.StepSucceeded {
				if _, err := engine.Advance(context.Background(), accepted.Record.OperationID); err != nil {
					t.Fatal(err)
				}
			}
			restarted := f.reopen(t)
			if status := f.storedOperation(t).Status; status != protocolstate.OperationRunning {
				t.Fatalf("operation after the restart = %s, want running", status)
			}
			requireStatesSince(t, f, before, test.rejected)
			settled, err := restarted.Run(context.Background(), accepted.Record.OperationID)
			if err != nil {
				t.Fatal(err)
			}
			requireRejectedDrainFailure(t, settled)
			requireStatesSince(t, f, before, test.rejected)
			requireNothingAfterDrain(t, f)
		})
	}
}

// requireServerLocked checks that another recovery, which the degraded state
// and an elapsed cooldown let through planning, is refused by the lock of the
// unfinished one.
func requireServerLocked(t *testing.T, f *recoverFixture) {
	t.Helper()
	other := recoverOperationRecord(f.schemas.ProtocolVersion(), "other-operation", 53)
	later := f.newWorkflow(t, f.store)
	later.now = func() time.Time { return time.Now().Add(11 * time.Minute) }
	steps, err := later.BuildPlan(context.Background(), other)
	if err != nil {
		t.Fatal(err)
	}
	other.Steps = steps
	scopes := []string{store.LogicalServerLockScope(startTestEnvID, startTestServerID)}
	if _, _, err := f.store.AcceptOperation(other, testProof(53), scopes); !errors.Is(err, store.ErrResourceConflict) {
		t.Fatalf("accept during the drain = %v, want %v", err, store.ErrResourceConflict)
	}
}

// TestServerRecoverCrashDuringDrain stops the controller after the drain
// reached the proxy and before its answer was recorded. The server is not
// ready while the drain is in flight or after the crash, and the new
// controller shows it draining and asks for an operator.
func TestServerRecoverCrashDuringDrain(t *testing.T) {
	for _, test := range recoverStartStates {
		t.Run(test.name, func(t *testing.T) {
			f, before := newRejectedDrainFixture(t, test.degraded)
			accepted := f.accept(t)
			crashed := &atomic.Bool{}
			f.recorders[recoverTestProxy].after = func(capability string) {
				if state := f.server(t).LifecycleState; state != protocolstate.ServerDegraded {
					t.Errorf("server state during %s = %s, want degraded", capability, state)
				}
				crashed.Store(true)
			}
			first := f.engine(t, &crashAfterRestartStore{BoltStore: f.store, crashed: crashed}, f.workflow)
			if _, err := first.Run(context.Background(), accepted.Record.OperationID); !errors.Is(err, errSimulatedCrash) {
				t.Fatalf("crashed run error = %v, want the simulated crash", err)
			}
			requireStatesSince(t, f, before, test.rejected)
			requireServerLocked(t, f)
			restarted := f.reopen(t)
			draining := append(append([]protocolstate.ServerState(nil), test.rejected...), protocolstate.ServerDraining)
			requireStatesSince(t, f, before, draining)
			settled, err := restarted.Run(context.Background(), accepted.Record.OperationID)
			if err != nil || settled.Record.Status != protocolstate.OperationNeedsOperator {
				t.Fatalf("restarted run = %s, %v; want needs_operator", settled.Record.Status, err)
			}
			requireStatesSince(t, f, before, draining)
			requireNothingAfterDrain(t, f)
		})
	}
}

// recoverUncertainDrains are the drain answers that do not prove the proxy
// left the backend as it was.
func recoverUncertainDrains() map[string]fakeadapter.Reply {
	unknown := recoverProxyReply("outcome_unknown", "unknown", "unknown")
	unknown.Outcome = adapter.OutcomeUnknown
	accepted := recoverProxyReply("accepted", "registered", "unknown")
	accepted.Outcome = adapter.OutcomeAccepted
	otherTarget := recoverProxyReply("rejected", "registered", "routable")
	otherTarget.Output = setRawField(otherTarget.Output, "target", `{"server_id":"start-test","environment_id":"staging","backend_id":"other","instance_ref":`+startTestInstance+`}`)
	return map[string]fakeadapter.Reply{
		"call fails":                     {Err: errors.New("proxy timeout")},
		"outcome unknown":                unknown,
		"accepted and pending":           accepted,
		"completed but only accepted":    recoverProxyReply("accepted", "registered", "unknown"),
		"rejection names another target": otherTarget,
	}
}

// TestServerRecoverUncertainDrainStaysDraining keeps a server draining under
// an operation that needs an operator when the drain's effect is not known.
func TestServerRecoverUncertainDrainStaysDraining(t *testing.T) {
	for name, reply := range recoverUncertainDrains() {
		t.Run(name, func(t *testing.T) {
			f := newRecoverFixture(t)
			f.script(t, f.proxy, recoverDrainCapability, reply)
			settled := f.run(t)
			if settled.Record.Status == protocolstate.OperationWaiting {
				if state := f.server(t).LifecycleState; state != protocolstate.ServerDraining {
					t.Fatalf("server state while the drain is pending = %s, want draining", state)
				}
				var err error
				if settled, err = f.engine(t, f.store, f.workflow).Run(context.Background(), f.operation.OperationID); err != nil {
					t.Fatal(err)
				}
			}
			if settled.Record.Status != protocolstate.OperationNeedsOperator {
				t.Fatalf("status = %s, want needs_operator", settled.Record.Status)
			}
			if state := f.server(t).LifecycleState; state != protocolstate.ServerDraining {
				t.Fatalf("server state = %s, want draining", state)
			}
			requireNothingAfterDrain(t, f)
		})
	}
}

// TestServerRecoverRefusedDispatchLeavesServerDegraded refuses the drain in
// the budget guard, after the step was claimed and before the proxy was
// called. Nothing was drained, so the server stays recoverable.
func TestServerRecoverRefusedDispatchLeavesServerDegraded(t *testing.T) {
	f := newRecoverFixture(t)
	before := len(f.server(t).LifecycleEvents)
	accepted := f.accept(t)
	claimEarlierRecovery(t, f, "concurrent-recover", time.Now().UTC())
	settled, err := f.engine(t, f.store, f.workflow).Run(context.Background(), accepted.Record.OperationID)
	if err != nil || settled.Record.Status != protocolstate.OperationFailed {
		t.Fatalf("run = %s, %v; want failed", settled.Record.Status, err)
	}
	if got := f.log.count(recoverDrainCapability); got != 0 {
		t.Fatalf("drain calls = %d, want 0", got)
	}
	requireStatesSince(t, f, before, []protocolstate.ServerState{protocolstate.ServerDegraded})
	summary, partial := string(stepField(settled.Record.Result, "outcome_summary")), string(stepField(settled.Record.Result, "partial"))
	if summary != `"Server recovery stopped before any mutation; the backend, game and runtime were left unchanged."` || partial != "false" {
		t.Fatalf("summary/partial = %s/%s, want nothing changed", summary, partial)
	}
}

// TestRecoverFailureSummaryOfAnUnconfirmedDrain builds the summary directly,
// because no workflow run fails with an unconfirmed drain.
func TestRecoverFailureSummaryOfAnUnconfirmedDrain(t *testing.T) {
	operation := store.OperationRecord{Steps: []store.OperationStep{{StepID: recoverDrainStep, Status: protocolstate.StepOutcomeUnknown, Attempt: 1}}}
	want := "Server recovery did not complete, and the proxy did not confirm the backend drained; check whether the proxy still routes players to it."
	if got := recoverFailureSummary(operation, recoverDrainMayHaveEffect(operation)); got != want {
		t.Fatalf("failure summary = %q", got)
	}
}
