package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// workflowPanicCanary stands for a secret inside a panic value.
const workflowPanicCanary = "workflow-panic-canary"

// panickingAdapter panics on every call after counting it.
type panickingAdapter struct {
	adapter.Implementation
	calls int
}

func (a *panickingAdapter) Invoke(context.Context, adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	a.calls++
	panic(errors.New(workflowPanicCanary))
}

// usePanickingAdapter replaces the fixture's adapter with one that panics.
func usePanickingAdapter(t *testing.T, fixture engineFixture) *panickingAdapter {
	t.Helper()
	registry, err := adapter.NewRegistry(workflowTestSchemas(t))
	if err != nil {
		t.Fatal(err)
	}
	panicking := &panickingAdapter{Implementation: fixture.adapter}
	if err := registry.Register(panicking); err != nil {
		t.Fatal(err)
	}
	fixture.engine.adapters = registry
	return panicking
}

func requireNoPanicText(t *testing.T, stored store.StoredOperation) {
	t.Helper()
	encoded, err := json.Marshal(stored.Record)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), workflowPanicCanary) {
		t.Fatal("the panic value was stored in the operation record")
	}
}

func requireErrorCode(t *testing.T, raw json.RawMessage, want string) {
	t.Helper()
	var problem struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(raw, &problem); err != nil {
		t.Fatal(err)
	}
	if problem.Code != want {
		t.Fatalf("error code = %q, want %q", problem.Code, want)
	}
}

// TestMutatingAdapterPanicIsReconciledNotRepeated pins that a mutating call
// that panicked may have taken effect: its outcome is unknown, and nothing
// sends it again before reconciliation.
func TestMutatingAdapterPanicIsReconciledNotRepeated(t *testing.T) {
	fixture := newEngineFixture(t, "adapter-panic", "1", nil)
	panicking := usePanickingAdapter(t, fixture)
	operationID := fixture.operation.Record.OperationID
	stored, err := fixture.engine.Advance(context.Background(), operationID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Record.Status != protocolstate.OperationReconciling || stored.Record.Steps[0].Status != protocolstate.StepOutcomeUnknown {
		t.Fatalf("state = %q/%q, want reconciling/outcome_unknown", stored.Record.Status, stored.Record.Steps[0].Status)
	}
	requireErrorCode(t, stored.Record.Steps[0].Error, "core.adapter.outcome_unknown")
	stored, err = fixture.engine.Run(context.Background(), operationID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Record.Status != protocolstate.OperationNeedsOperator || panicking.calls != 1 {
		t.Fatalf("status = %q after %d adapter calls, want needs_operator after 1", stored.Record.Status, panicking.calls)
	}
	requireNoPanicText(t, stored)
}

func TestReadOnlyAdapterPanicFailsTheOperation(t *testing.T) {
	fixture := newEngineFixtureWithMutating(t, "read-panic", "1", nil, false)
	panicking := usePanickingAdapter(t, fixture)
	stored, err := fixture.engine.Run(context.Background(), fixture.operation.Record.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Record.Status != protocolstate.OperationFailed || panicking.calls != 1 {
		t.Fatalf("status = %q after %d adapter calls, want failed after 1", stored.Record.Status, panicking.calls)
	}
	requireErrorCode(t, stored.Record.Error, "core.adapter.invocation_failed")
	requireNoPanicText(t, stored)
}

// TestWorkflowPanicOnceIsRecoveredLikeACrash pins what makes it safe to keep
// running after a panic in workflow code: the panic releases the operation,
// writes nothing, and the next run reconciles the claimed step before it
// dispatches anything.
func TestWorkflowPanicOnceIsRecoveredLikeACrash(t *testing.T) {
	fixture := newEngineFixture(t, "definition-panic", "1", nil)
	panicked := false
	fixture.definition.dispatchGuard = func(context.Context, store.OperationRecord, store.OperationStep) error {
		if !panicked {
			panicked = true
			panic(workflowPanicCanary)
		}
		return nil
	}
	reconciled := 0
	fixture.definition.reconcileFn = func(context.Context, store.OperationRecord, store.OperationStep) (Resolution, error) {
		reconciled++
		return Resolution{State: ResolutionSafeToRetry}, nil
	}
	operationID := fixture.operation.Record.OperationID
	runAndRecover(t, fixture.engine, operationID)
	stored, err := fixture.store.GetOperation(operationID)
	if err != nil || stored.Record.Status != protocolstate.OperationRunning || stored.Record.Steps[0].Status != protocolstate.StepRunning {
		t.Fatalf("stored state = %q/%q, err = %v, want running/running", stored.Record.Status, stored.Record.Steps[0].Status, err)
	}
	requireNoPanicText(t, stored)
	stored, err = fixture.engine.Run(context.Background(), operationID)
	if err != nil || stored.Record.Status != protocolstate.OperationSucceeded {
		t.Fatalf("next run = %q, err = %v, want succeeded", stored.Record.Status, err)
	}
	if reconciled != 1 || len(fixture.adapter.Calls()) != 1 {
		t.Fatalf("reconciled %d times with %d adapter calls, want 1 and 1", reconciled, len(fixture.adapter.Calls()))
	}
}

// runAndRecover runs an operation that must panic, as the runner would.
func runAndRecover(t *testing.T, engine *Engine, operationID string) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatal("the run did not panic")
		}
	}()
	_, _ = engine.Run(context.Background(), operationID)
}
