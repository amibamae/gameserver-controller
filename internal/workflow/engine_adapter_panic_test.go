package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/panicguard"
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

// TestWorkflowPanicHoldsTheOperationForAnOperator pins that a panic in a
// definition ends in a durable hold, so it is not retried forever.
func TestWorkflowPanicHoldsTheOperationForAnOperator(t *testing.T) {
	fixture := newEngineFixture(t, "definition-panic", "1", nil)
	fixture.definition.dispatchGuard = func(context.Context, store.OperationRecord, store.OperationStep) error {
		panic(workflowPanicCanary)
	}
	operationID := fixture.operation.Record.OperationID
	stored, err := fixture.engine.Run(context.Background(), operationID)
	var contained *panicguard.Error
	if !errors.As(err, &contained) || err.Error() != "workflow panicked (string)" {
		t.Fatalf("run error = %v, want the contained panic", err)
	}
	if stored.Record.Status != protocolstate.OperationNeedsOperator || stored.Record.Steps[0].Status != protocolstate.StepOutcomeUnknown {
		t.Fatalf("state = %q/%q, want needs_operator/outcome_unknown", stored.Record.Status, stored.Record.Steps[0].Status)
	}
	requireErrorCode(t, stored.Record.Error, "core.workflow.internal_error")
	requireNoPanicText(t, stored)
	if len(fixture.adapter.Calls()) != 0 {
		t.Fatalf("the adapter was called %d times", len(fixture.adapter.Calls()))
	}
	durable, err := fixture.store.GetOperation(operationID)
	if err != nil || durable.Record.Status != protocolstate.OperationNeedsOperator {
		t.Fatalf("durable status = %q, err = %v", durable.Record.Status, err)
	}
	if _, err := fixture.engine.Advance(context.Background(), operationID); !errors.Is(err, ErrNeedsOperator) {
		t.Fatalf("advance after the hold = %v, want ErrNeedsOperator", err)
	}
}

// panickingStore panics on writes, or on the reads after the first failAfter.
type panickingStore struct {
	store.OperationStore
	reads     int
	failAfter int
}

func (s *panickingStore) GetOperation(operationID string) (store.StoredOperation, error) {
	s.reads++
	if s.reads > s.failAfter {
		return store.StoredOperation{}, errors.New("store unavailable")
	}
	return s.OperationStore.GetOperation(operationID)
}

func (s *panickingStore) UpdateOperation(uint64, store.OperationRecord) (store.StoredOperation, error) {
	panic("write failed")
}

// TestWorkflowPanicBeforeStartLeavesTheOperationPending pins that a panic
// before the first durable write leaves the operation to be retried, since a
// pending operation cannot be held, and that its reservation is released.
func TestWorkflowPanicBeforeStartLeavesTheOperationPending(t *testing.T) {
	fixture := newEngineFixture(t, "pending-panic", "1", nil)
	healthy := fixture.engine.store
	fixture.engine.store = &panickingStore{OperationStore: healthy, failAfter: 10}
	operationID := fixture.operation.Record.OperationID
	stored, err := fixture.engine.Advance(context.Background(), operationID)
	if !errors.Is(err, ErrNotRecoverable) || stored.Record.Status != protocolstate.OperationPending {
		t.Fatalf("status = %q, err = %v, want pending and ErrNotRecoverable", stored.Record.Status, err)
	}
	want := "workflow panicked (string)\n" + ErrNotRecoverable.Error() + ": pending operation cannot be suspended without starting"
	if err.Error() != want {
		t.Fatalf("advance error = %q, want %q", err, want)
	}
	fixture.engine.store = healthy
	stored, err = fixture.engine.Run(context.Background(), operationID)
	if err != nil || stored.Record.Status != protocolstate.OperationSucceeded {
		t.Fatalf("rerun status = %q, err = %v, want succeeded", stored.Record.Status, err)
	}
}

func TestWorkflowPanicReportsAnUnreadableOperation(t *testing.T) {
	fixture := newEngineFixture(t, "unreadable-panic", "1", nil)
	fixture.engine.store = &panickingStore{OperationStore: fixture.engine.store, failAfter: 1}
	stored, err := fixture.engine.Advance(context.Background(), fixture.operation.Record.OperationID)
	if err == nil || err.Error() != "workflow panicked (string)\nstore unavailable" {
		t.Fatalf("advance error = %v", err)
	}
	if stored.Record.OperationID != "" {
		t.Fatalf("returned an operation that could not be read: %q", stored.Record.OperationID)
	}
}

// panicAfterCompletion panics while releasing resources of a finished
// operation, after its final record has committed.
type panicAfterCompletion struct{ *projectingTestDefinition }

func (panicAfterCompletion) cleanupTerminalOperation(store.OperationRecord) {
	panic(workflowPanicCanary)
}

// TestWorkflowPanicAfterCompletionKeepsTheFinalResult pins that a decided
// operation is returned as it is, with only the contained panic as the error.
func TestWorkflowPanicAfterCompletionKeepsTheFinalResult(t *testing.T) {
	fixture := newLifecycleEngineFixture(t)
	definitions := NewDefinitions()
	projecting := &projectingTestDefinition{testDefinition: fixture.definition}
	if err := definitions.Register(fixture.operation.Record.OperationType, panicAfterCompletion{projecting}); err != nil {
		t.Fatal(err)
	}
	fixture.engine.definitions = definitions
	stored, err := fixture.engine.Run(context.Background(), fixture.operation.Record.OperationID)
	if err == nil || err.Error() != "workflow panicked (string)" {
		t.Fatalf("run error = %v, want only the contained panic", err)
	}
	if stored.Record.Status != protocolstate.OperationSucceeded {
		t.Fatalf("status = %q, want succeeded", stored.Record.Status)
	}
}
