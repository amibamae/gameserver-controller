package workflow

import (
	"context"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// Reconcile never replays a mutating recovery step. An uncertain restart is
// inspected with the exact pinned read-only capability: a unit still
// stopping or starting is pending, and anything else needs an operator,
// because inspection alone cannot prove the clean stop a completed restart
// requires and no read-only capability reports the restart operation's own
// completion. An uncertain drain, save or registration needs an operator.
func (w *ServerRecoverWorkflow) Reconcile(ctx context.Context, operation store.OperationRecord, step store.OperationStep) (Resolution, error) {
	needsOperator := Resolution{State: ResolutionNeedsOperator, ExternalOperationRef: step.ExternalOperationRef}
	if ctx == nil || step.StepID != recoverRestartStep || step.CapabilityName != "execution.unit.restart" {
		return needsOperator, nil
	}
	inspect := operationStep(operation, recoverVerifyRuntimeStep)
	if !pinnedUnitInspect(inspect, step) {
		return needsOperator, nil
	}
	observed, ok := observeUnit(ctx, w.adapters, w.schemas, unitProbe{
		operation: operation, step: step, inspect: inspect, unitRef: stepUnitRef(step),
		requestID: reconcileRequestID(operation.OperationID, step.StepID, "reconcile-restart", step.Attempt),
	})
	if !ok {
		return needsOperator, nil
	}
	switch observed.State {
	case "stopping", "starting":
		return Resolution{State: ResolutionPending, ExternalOperationRef: step.ExternalOperationRef}, nil
	}
	return needsOperator, nil
}
