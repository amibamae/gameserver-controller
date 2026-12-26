package workflow

import (
	"context"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// Reconcile never replays a mutating recovery step. An uncertain restart or
// registration is resolved only by a read-only inspection of the exact unit
// or backend. A read after the restart is repeated. An uncertain drain or save
// needs an operator.
func (w *ServerRecoverWorkflow) Reconcile(ctx context.Context, operation store.OperationRecord, step store.OperationStep) (Resolution, error) {
	needsOperator := Resolution{State: ResolutionNeedsOperator, ExternalOperationRef: step.ExternalOperationRef}
	if ctx == nil {
		return needsOperator, nil
	}
	switch step.StepID {
	case recoverRestartStep:
		return w.reconcileRestart(ctx, operation, step), nil
	case recoverRegisterStep:
		return w.reconcileRegister(ctx, operation, step), nil
	case recoverVerifyRuntimeStep, recoverReadinessStep:
		return Resolution{State: ResolutionSafeToRetry, ExternalOperationRef: step.ExternalOperationRef}, nil
	}
	return needsOperator, nil
}

// reconcileRestart inspects the unit with the exact pinned read-only
// capability: a unit still stopping or starting is pending, and anything else
// needs an operator, because inspection alone cannot prove the clean stop a
// completed restart requires and no read-only capability reports the restart
// operation's own completion.
func (w *ServerRecoverWorkflow) reconcileRestart(ctx context.Context, operation store.OperationRecord, step store.OperationStep) Resolution {
	needsOperator := Resolution{State: ResolutionNeedsOperator, ExternalOperationRef: step.ExternalOperationRef}
	inspect := operationStep(operation, recoverVerifyRuntimeStep)
	if step.CapabilityName != "execution.unit.restart" || !pinnedUnitInspect(inspect, step) {
		return needsOperator
	}
	observed, ok := observeUnit(ctx, w.adapters, w.schemas, unitProbe{
		operation: operation, step: step, inspect: inspect, unitRef: stepUnitRef(step),
		requestID: reconcileRequestID(operation.OperationID, step.StepID, "reconcile-restart", step.Attempt),
	})
	if !ok {
		return needsOperator
	}
	switch observed.State {
	case "stopping", "starting":
		return Resolution{State: ResolutionPending, ExternalOperationRef: step.ExternalOperationRef}
	}
	return needsOperator
}
