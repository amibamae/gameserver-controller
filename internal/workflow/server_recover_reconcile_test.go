package workflow

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// TestServerRecoverReconcilesUncertainRestartWithoutReplay makes the
// restart time out or report an unknown outcome. Reconciliation inspects
// the exact unit: while it is still starting the operation waits, and a
// new running runtime without proof of a clean stop goes to an operator.
// The restart is never sent twice and the backend is never re-registered.
func TestServerRecoverReconcilesUncertainRestartWithoutReplay(t *testing.T) {
	tests := []struct {
		name  string
		reply fakeadapter.Reply
	}{
		{"restart timeout", fakeadapter.Reply{Err: &adapter.InvocationError{MayHaveSideEffects: true, Cause: context.DeadlineExceeded}}},
		{"restart outcome unknown", recoverUnknownRestartReply()},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newRecoverFixture(t)
			f.script(t, f.execution, "execution.unit.restart", test.reply)
			f.script(t, f.execution, "execution.unit.inspect", recoverUnitReply("running", recoverTestOldRuntime),
				recoverUnitReply("starting", ""), recoverUnitReply("running", recoverTestNewRuntime))
			accepted := f.accept(t)
			engine := f.engine(t, f.store, f.workflow)
			waiting, err := engine.Run(context.Background(), accepted.Record.OperationID)
			if err != nil || waiting.Record.Status != protocolstate.OperationWaiting {
				t.Fatalf("first run = %s, %v; want waiting while the unit is starting", waiting.Record.Status, err)
			}
			suspended, err := engine.Run(context.Background(), accepted.Record.OperationID)
			if err != nil || suspended.Record.Status != protocolstate.OperationNeedsOperator {
				t.Fatalf("second run = %s, %v; want needs_operator", suspended.Record.Status, err)
			}
			if code, _ := operationError(t, suspended.Record.Error); code != "core.reconciliation.operator_required" {
				t.Fatalf("suspension code = %s", code)
			}
			if got := f.log.count("execution.unit.restart"); got != 1 {
				t.Fatalf("restart calls = %d, want exactly 1", got)
			}
			if got := f.log.count("execution.unit.inspect"); got != 3 {
				t.Fatalf("inspect calls = %d, want the pre-restart inspection and two reconciliations", got)
			}
			f.requireNotRegistered(t)
			f.requireNoHostingMutation(t)
			if state := f.server(t).LifecycleState; state != protocolstate.ServerStopping {
				t.Fatalf("server state = %s, want stopping until an operator resolves the restart", state)
			}
		})
	}
}

// crashAfterRestartStore is one controller process's view of the store: it
// dies, failing every later write, once crashed is set.
type crashAfterRestartStore struct {
	*store.BoltStore
	crashed *atomic.Bool
}

func (s *crashAfterRestartStore) UpdateOperation(revision uint64, next store.OperationRecord) (store.StoredOperation, error) {
	if s.crashed.Load() {
		return store.StoredOperation{}, errSimulatedCrash
	}
	return s.BoltStore.UpdateOperation(revision, next)
}

func (s *crashAfterRestartStore) UpdateOperationAndLogicalServer(revision uint64, next store.OperationRecord, serverRevision uint64, server store.LogicalServer) (store.StoredOperation, store.StoredLogicalServer, error) {
	if s.crashed.Load() {
		return store.StoredOperation{}, store.StoredLogicalServer{}, errSimulatedCrash
	}
	return s.BoltStore.UpdateOperationAndLogicalServer(revision, next, serverRevision, server)
}

// TestServerRecoverControllerCrashAfterRestartDispatchDoesNotRestartTwice
// kills the controller after the restart reached the execution adapter and
// before its result was recorded. A new controller reopens the same store,
// recovers the running step as unknown, reconciles it by inspection and
// suspends it for an operator: the restart is not sent again, the budget
// keeps one attempt, and the backend stays drained.
func TestServerRecoverControllerCrashAfterRestartDispatchDoesNotRestartTwice(t *testing.T) {
	f := newRecoverFixture(t)
	accepted := f.accept(t)
	crashed := &atomic.Bool{}
	f.recorders["execution.fake"].after = func(capability string) {
		if capability == "execution.unit.restart" {
			crashed.Store(true)
		}
	}
	first := f.engine(t, &crashAfterRestartStore{BoltStore: f.store, crashed: crashed}, f.workflow)
	if _, err := first.Run(context.Background(), accepted.Record.OperationID); !errors.Is(err, errSimulatedCrash) {
		t.Fatalf("crashed run error = %v, want the simulated crash", err)
	}
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	f.recorders["execution.fake"].after = nil
	f.openStore(t, f.path)
	if step := operationStep(f.storedOperation(t), recoverRestartStep); step.Status != protocolstate.StepRunning || step.Attempt != 1 {
		t.Fatalf("restart step after crash = %s/%d, want running/1", step.Status, step.Attempt)
	}
	restarted := f.engine(t, f.store, f.newWorkflow(t, f.store))
	if _, err := restarted.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	settled, err := restarted.Run(context.Background(), accepted.Record.OperationID)
	if err != nil || settled.Record.Status != protocolstate.OperationNeedsOperator {
		t.Fatalf("restarted run = %s, %v; want needs_operator", settled.Record.Status, err)
	}
	if got := f.log.count("execution.unit.restart"); got != 1 {
		t.Fatalf("restart calls = %d across both controllers, want 1", got)
	}
	if again, err := restarted.Run(context.Background(), accepted.Record.OperationID); !errors.Is(err, ErrNeedsOperator) && (err != nil || again.Record.Status != protocolstate.OperationNeedsOperator) {
		t.Fatalf("third run = %s, %v", again.Record.Status, err)
	}
	if got := f.log.count("execution.unit.restart"); got != 1 {
		t.Fatalf("restart calls after another run = %d, want 1", got)
	}
	f.requireNotRegistered(t)
	f.requireNoHostingMutation(t)
	attempts, err := f.store.RecoveryAttempts(startTestEnvID, startTestServerID)
	if err != nil || len(attempts) != 1 {
		t.Fatalf("recovery attempts after crash = %#v, %v; want one", attempts, err)
	}
	if state := f.server(t).LifecycleState; state != protocolstate.ServerStopping {
		t.Fatalf("server state = %s, want stopping", state)
	}
}

// TestServerRecoverRestartReconcileRefusals inspects a unit that is still
// starting. A bound restart waits for it. A step that is not tied to the
// pinned inspection is never inspected, and a failed inspection proves nothing.
func TestServerRecoverRestartReconcileRefusals(t *testing.T) {
	f := newRecoverFixture(t)
	f.run(t)
	record := f.storedOperation(t)
	starting := recoverUnitReply("starting", "")
	failed := fakeadapter.Reply{Err: &adapter.InvocationError{Cause: context.DeadlineExceeded}}
	unchanged := func(*store.OperationStep) {}
	for _, test := range []struct {
		name        string
		change      func(*store.OperationStep)
		reply       fakeadapter.Reply
		want        ResolutionState
		inspections int
	}{
		{"bound restart", unchanged, starting, ResolutionPending, 1},
		{"another capability", func(step *store.OperationStep) { step.CapabilityName = "execution.unit.start" }, starting, ResolutionNeedsOperator, 0},
		{"another adapter", func(step *store.OperationStep) { step.AdapterID = "execution.other" }, starting, ResolutionNeedsOperator, 0},
		{"failed inspection", unchanged, failed, ResolutionNeedsOperator, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			f.script(t, f.execution, "execution.unit.inspect", test.reply)
			before := f.log.count("execution.unit.inspect")
			step := operationStep(record, recoverRestartStep)
			test.change(&step)
			resolution, err := f.workflow.Reconcile(context.Background(), record, step)
			if err != nil || resolution.State != test.want || len(resolution.Output) != 0 {
				t.Fatalf("resolution = %#v, %v; want %s", resolution, err, test.want)
			}
			if got := f.log.count("execution.unit.inspect") - before; got != test.inspections {
				t.Fatalf("inspections = %d, want %d", got, test.inspections)
			}
		})
	}
}
