package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// Audit C17 (requirement L76): when a definition's failure result cannot be
// stored, the engine still records the failed operation, its exact error and
// its step evidence, and stores no result rather than an invalid one.

// failureResultDefinition returns a fixed failure result or error.
type failureResultDefinition struct {
	*testDefinition
	result json.RawMessage
	err    error
}

func (d failureResultDefinition) BuildFailureResult(context.Context, store.OperationRecord, store.OperationStep, json.RawMessage) (json.RawMessage, error) {
	return d.result, d.err
}

func TestEngineDropsFailureResultsThatCannotBeStored(t *testing.T) {
	missingFields := json.RawMessage(`{"outcome_summary":"failed","operation_type":"` + testOperationType + `"}`)
	for _, tc := range []struct {
		name   string
		result json.RawMessage
		err    error
	}{
		{name: "builder error", result: genericResult(testOperationType), err: errors.New("cannot summarize")},
		{name: "not an object", result: json.RawMessage(`[]`)},
		{name: "another operation type", result: genericResult("server.stop")},
		{name: "schema invalid", result: missingFields},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := runDefinitiveFailure(t, failureResultDefinition{result: tc.result, err: tc.err})
			if len(record.Result) != 0 {
				t.Fatalf("stored failure result = %s, want none", record.Result)
			}
		})
	}
	t.Run("valid result is stored", func(t *testing.T) {
		record := runDefinitiveFailure(t, failureResultDefinition{result: genericResult(testOperationType)})
		if !equalJSON(record.Result, genericResult(testOperationType)) {
			t.Fatalf("stored failure result = %s, want the builder's result", record.Result)
		}
	})
}

// runDefinitiveFailure fails a running test operation through reconciliation
// with definition installed, checks the error and step evidence the engine
// keeps, and returns the stored record.
func runDefinitiveFailure(t *testing.T, definition failureResultDefinition) store.OperationRecord {
	t.Helper()
	definitive := advanceRefactorDefinitiveError("engine-r5")
	env := engineR5NewEnv(t, engineR5Options{seed: engineR5Seed(protocolstate.OperationRunning, "step-1", protocolstate.StepOutcomeUnknown)})
	env.fixture.definition.resolution = Resolution{State: ResolutionDefinitiveError, Error: definitive}
	definition.testDefinition = env.fixture.definition
	engineR5Replace(t, env, definition)
	if _, err := env.engine.Advance(env.ctx, env.id); err != nil {
		t.Fatal(err)
	}
	record := env.store.engineR5Record(t, 0)
	if record.Status != protocolstate.OperationFailed || !equalJSON(record.Error, definitive) {
		t.Fatalf("operation status = %q, error = %s, want failed with the definitive error", record.Status, record.Error)
	}
	if len(record.Steps) != 1 || record.Steps[0].Status != protocolstate.StepFailed || !equalJSON(record.Steps[0].Error, definitive) {
		t.Fatalf("failed step evidence = %+v, want step-1 failed with the definitive error", record.Steps)
	}
	return record
}
