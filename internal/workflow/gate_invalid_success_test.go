package workflow

import (
	"context"
	"errors"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// The fixture's definition returns a generic success envelope. A standard
// server.start must supply its typed data even after the adapter has succeeded.
func TestEngineSuspendsStartWithoutTypedSuccessResult(t *testing.T) {
	const operationID = "untyped-start-result"
	f := newEngineFixtureForOperation(t, operationID, "1", completedReplies(1), true, "server.start", true)
	if _, err := f.engine.Run(context.Background(), operationID); err != nil {
		t.Fatal(err)
	}

	stored, err := f.store.GetOperation(operationID)
	if err != nil {
		t.Fatal(err)
	}
	checkSuspendedUntypedStart(t, stored.Record)

	retry, err := f.engine.Run(context.Background(), operationID)
	if !errors.Is(err, ErrNeedsOperator) {
		t.Fatalf("rerun error = %v, want %v", err, ErrNeedsOperator)
	}
	if retry.Revision != stored.Revision || len(f.adapter.Calls()) != 1 {
		t.Fatal("rerun rewrote the operation or replayed the completed effect")
	}
}

func checkSuspendedUntypedStart(t *testing.T, record store.OperationRecord) {
	t.Helper()
	if record.Status != protocolstate.OperationNeedsOperator || errorCode(record.Error) != "core.workflow.result_invalid" {
		t.Fatalf("operation status = %q, error = %s", record.Status, record.Error)
	}
	if len(record.Result) != 0 || record.CompletedAt != nil {
		t.Fatalf("suspended operation recorded completion: result = %s, completed_at = %v", record.Result, record.CompletedAt)
	}
	if len(record.Steps) != 1 {
		t.Fatalf("operation retained %d steps, want 1", len(record.Steps))
	}
	step := record.Steps[0]
	if step.Status != protocolstate.StepSucceeded || step.Attempt != 1 || !equalJSON(step.Output, []byte(testExternalRef)) {
		t.Fatalf("completed step evidence changed: status = %q, attempt = %d, output = %s", step.Status, step.Attempt, step.Output)
	}
}
