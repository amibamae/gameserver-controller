package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// refusingDefinition refuses, once its precondition fails, with a definitive
// error.
type refusingDefinition struct {
	*projectingTestDefinition
	refusal json.RawMessage
}

func (d refusingDefinition) HandlePreconditionFailure(context.Context, store.OperationRecord, store.OperationStep, error) (Resolution, error) {
	return Resolution{State: ResolutionDefinitiveError, Error: d.refusal}, nil
}

// refusedRetry is what a refused step leaves in the store.
type refusedRetry struct {
	operation protocolstate.OperationStatus
	step      protocolstate.StepStatus
	attempt   int
	code      string
	locked    bool
}

// refusedRetryLocked reports whether the operation's server is still locked.
func refusedRetryLocked(t *testing.T, f engineFixture) bool {
	t.Helper()
	_, err := f.store.GetResourceLock(store.LogicalServerLockScope("staging", "server-1"))
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	return err == nil
}

// TestEngineSettlesARefusedRetryInTheRealStore runs one changing step on the
// bolt store, whose first call has an unknown outcome. The definition would
// refuse the step in each case. Only a step that was proven not to have taken
// effect, or that never ran, may end the operation, and only that releases
// the server.
func TestEngineSettlesARefusedRetryInTheRealStore(t *testing.T) {
	unmet := errors.New("precondition unmet")
	for _, tc := range []struct {
		name       string
		unmetFirst bool
		reconciled ResolutionState
		want       refusedRetry
	}{
		{"proven not taken", false, ResolutionSafeToRetry,
			refusedRetry{protocolstate.OperationFailed, protocolstate.StepFailed, 1, "hosting.test.rejected", false}},
		{"never ran", true, ResolutionSafeToRetry,
			refusedRetry{protocolstate.OperationFailed, protocolstate.StepPending, 0, "hosting.test.rejected", false}},
		{"not settled", false, ResolutionNeedsOperator,
			refusedRetry{protocolstate.OperationNeedsOperator, protocolstate.StepOutcomeUnknown, 1, "core.reconciliation.operator_required", true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unknown := fakeadapter.Reply{Outcome: adapter.OutcomeUnknown, Output: json.RawMessage(testExternalRef), ObservedAt: time.Now().UTC()}
			f := newEngineFixtureForOperation(t, "refused-retry", "1", []fakeadapter.Reply{unknown}, true, "server.workflowtest", true)
			id := f.operation.Record.OperationID
			if tc.unmetFirst {
				f.definition.preconditionErr = unmet
			}
			f.definition.reconcileFn = func(context.Context, store.OperationRecord, store.OperationStep) (Resolution, error) {
				f.definition.preconditionErr = unmet
				return Resolution{State: tc.reconciled}, nil
			}
			definitions := NewDefinitions()
			refusing := refusingDefinition{&projectingTestDefinition{testDefinition: f.definition}, advanceRefactorDefinitiveError(id)}
			if err := definitions.Register("server.workflowtest", refusing); err != nil {
				t.Fatal(err)
			}
			f.engine.definitions = definitions
			ended, err := f.engine.Run(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			step := ended.Record.Steps[0]
			got := refusedRetry{ended.Record.Status, step.Status, step.Attempt, errorCode(ended.Record.Error), refusedRetryLocked(t, f)}
			if got != tc.want {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
			if tc.want.step == protocolstate.StepFailed && !equalJSON(step.Error, refusing.refusal) {
				t.Errorf("step error = %s, want the refusal %s", step.Error, refusing.refusal)
			}
			if calls := len(f.adapter.Calls()); calls != tc.want.attempt {
				t.Errorf("the adapter was called %d times, want %d", calls, tc.want.attempt)
			}
		})
	}
}
