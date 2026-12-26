package workflow

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// ValidateCompletion requires every recovery postcondition: a confirmed
// drain and save, a clean restart to a different runtime, fresh readiness
// bound to that runtime, and a confirmed registration of the exact backend,
// each observed in that order.
func (w *ServerRecoverWorkflow) ValidateCompletion(ctx context.Context, operation store.OperationRecord) error {
	if ctx == nil || operation.OperationType != "server.recover" {
		return errors.New("server.recover completion validation requires an operation and context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !recoverMutationsConfirmed(operation) {
		return errors.New("drain, game save, clean restart and new runtime were not all confirmed")
	}
	stored, err := w.servers.GetLogicalServer(operation.Target.EnvironmentID, operation.Target.ServerID)
	if err != nil {
		return err
	}
	if _, err := w.recoverFreshReadiness(operation, stored.Record); err != nil {
		return err
	}
	if !recoverRegisterConfirmed(operation) {
		return errors.New("proxy did not confirm the exact backend registered and routable")
	}
	return checkRecoverOrder(operation, w.clock())
}

func recoverMutationsConfirmed(operation store.OperationRecord) bool {
	_, saved := recoverSaveOutput(operation)
	_, restarted := recoverNewRuntime(operation)
	return recoverDrainConfirmed(operation) && saved && restarted
}

// BuildSuccessResult reports the evidence of each recovery stage, with the
// readiness assertion that was sent to the proxy.
func (w *ServerRecoverWorkflow) BuildSuccessResult(ctx context.Context, operation store.OperationRecord) (json.RawMessage, error) {
	stored, err := loadCompletedServer(ctx, operation, w.ValidateCompletion, w.servers)
	if err != nil {
		return nil, err
	}
	// ValidateCompletion has just proved that every output below decodes
	// and is bound to this plan.
	drain, _ := recoverProxyOutput(operation, recoverDrainStep)
	save, _ := recoverSaveOutput(operation)
	restart, _ := recoverRestartOutputOf(operation)
	register, _ := recoverProxyOutput(operation, recoverRegisterStep)
	registerInput := operationStep(operation, recoverRegisterStep).ResolvedInput
	backendID := stepField(stepField(registerInput, "target"), "backend_id")
	return json.Marshal(lifecycleSuccess{
		operationType: "server.recover",
		summary:       "The backend was drained, game data saved, and the runtime restarted in place; it was re-registered only after fresh readiness of the new runtime.",
		state:         protocolstate.ServerReady, data: map[string]any{
			"unit_ref": restart.UnitRef, "previous_runtime_id": restart.PreviousRuntimeID, "runtime_id": restart.RuntimeID,
			"proxy_drain": map[string]any{"backend_id": backendID, "outcome": "drained", "observed_at": drain.ObservedAt},
			"game_save":   map[string]any{"save_step_id": recoverSaveStep, "outcome": "confirmed", "saved_at": save.SavedAt, "observed_at": save.ObservedAt},
			"restart": map[string]any{
				"outcome": "restarted", "clean_stop_confirmed": true, "force_used": false, "observed_at": restart.ObservedAt,
			},
			"readiness_assertion": stepField(registerInput, "readiness_assertion"),
			"proxy_registration":  map[string]any{"backend_id": backendID, "outcome": "registered", "observed_at": register.ObservedAt},
		},
	}.document(operation, stored.Record))
}

// recoverFailureSummary says how far recovery got. A failure before the drain,
// or a drain that definitely had no effect, changed nothing. The backend is
// called drained only when the proxy's last answer about it says so.
func recoverFailureSummary(operation store.OperationRecord, mutated bool) string {
	switch {
	case recoverDrainRejected(operation):
		return "Server recovery stopped because the proxy rejected the backend drain; this recovery changed nothing, and no game save or restart was issued."
	case !mutated:
		return "Server recovery stopped before any mutation; the backend, game and runtime were left unchanged."
	case recoverRegisterConfirmed(operation):
		return "The proxy confirmed the backend registered, but server recovery was not proven; check the backend and the server before relying on them."
	case operationStep(operation, recoverRegisterStep).Attempt > 0 && !recoverBackendDrained(operation, recoverRegisterStep):
		return "Server recovery did not complete, and the proxy did not confirm the backend registration it was sent; check whether the proxy routes players to the backend."
	// The engine sends every such drain to an operator today, so this only
	// keeps the default below from claiming an unconfirmed drain.
	case !recoverDrainConfirmed(operation):
		return "Server recovery did not complete, and the proxy did not confirm the backend drained; check whether the proxy still routes players to it."
	default:
		return "Server recovery did not complete; the backend stays drained until fresh readiness of a new runtime is proven."
	}
}

// BuildFailureResult records how far recovery got.
func (w *ServerRecoverWorkflow) BuildFailureResult(_ context.Context, operation store.OperationRecord, step store.OperationStep, failure json.RawMessage) (json.RawMessage, error) {
	// The engine marks the failing step failed before it asks for this result,
	// so no drain is still running here.
	mutated := recoverDrainMayHaveEffect(operation)
	result := lifecycleResult{
		operationType: "server.recover", summary: recoverFailureSummary(operation, mutated),
		failed: failedStepSummaries(step, failure),
		unresolved: unresolvedLifecycleConditions(operation, step, "server.recover",
			"The adapter calls completed, but the drain, save, restart, readiness and registration postconditions were not all satisfied."),
		partial: mutated,
	}
	if len(operation.Target.InstanceRef) > 0 {
		result.affected = []any{operation.Target.InstanceRef}
	}
	return json.Marshal(result.document(operation))
}
