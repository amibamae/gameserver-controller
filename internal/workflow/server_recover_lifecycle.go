package workflow

import (
	"errors"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// recoverProjection derives the next state of a server in one lifecycle
// state from the durable recovery progress. It returns false when the
// server keeps its state.
type recoverProjection func(store.OperationRecord) (protocolstate.ServerState, bool)

// recoverProjections is the in-place restart path through legal lifecycle
// transitions: ready -> degraded (drain dispatched, after this operation's
// own health check found the health lost) -> draining (the drain took effect
// or may have) -> stopping (restart dispatched) -> stopped (the previous
// runtime confirmed cleanly stopped and a new one running) -> starting (new
// runtime inspected) -> validating (readiness dispatched) -> ready
// (registration dispatched after fresh readiness). A drain that definitely
// had no effect leaves the server degraded, so a later recovery may try
// again. A failure after the drain leaves it failed or degraded. The server
// is never ready while a drain may be in flight.
var recoverProjections = map[protocolstate.ServerState]recoverProjection{
	protocolstate.ServerReady:      projectRecoverFromReady,
	protocolstate.ServerDegraded:   projectRecoverFromDegraded,
	protocolstate.ServerDraining:   projectRecoverFromDraining,
	protocolstate.ServerStopping:   projectRecoverFromStopping,
	protocolstate.ServerStopped:    projectRecoverFromStopped,
	protocolstate.ServerStarting:   projectRecoverFromStarting,
	protocolstate.ServerValidating: projectRecoverFromValidating,
}

// ProjectLifecycle derives recovery's lifecycle states only from durable
// step progress. It makes no external calls.
func (w *ServerRecoverWorkflow) ProjectLifecycle(operation store.OperationRecord, current store.StoredLogicalServer) (store.LogicalServer, bool, error) {
	if !projectionTargets(operation, "server.recover", current.Record) {
		return store.LogicalServer{}, false, errors.New("server.recover lifecycle projection target mismatch")
	}
	project, tracked := recoverProjections[current.Record.LifecycleState]
	if !tracked {
		return current.Record, false, nil
	}
	state, changed := project(operation)
	if !changed {
		return current.Record, false, nil
	}
	next := current.Record
	next.LifecycleState = state
	next.DesiredState = "running"
	return next, true, nil
}

func recoverStepLeftPending(operation store.OperationRecord, stepID string) bool {
	step := operationStep(operation, stepID)
	return step.StepID != "" && step.Status != protocolstate.StepPending
}

// projectRecoverFromReady degrades a ready server once the drain is
// dispatched, which requires observed lost health. It does not show draining
// yet, because the protocol has no way back from draining to degraded if the
// proxy rejects the drain. After registration, a failed operation degrades it.
func projectRecoverFromReady(operation store.OperationRecord) (protocolstate.ServerState, bool) {
	if recoverStepLeftPending(operation, recoverRegisterStep) {
		return protocolstate.ServerDegraded, operation.Status == protocolstate.OperationFailed
	}
	return protocolstate.ServerDegraded, recoverStepLeftPending(operation, recoverDrainStep)
}

// projectRecoverFromDegraded drains a degraded server once the drain took
// effect or may have; a server degraded by this operation's own failure
// stays so.
func projectRecoverFromDegraded(operation store.OperationRecord) (protocolstate.ServerState, bool) {
	return protocolstate.ServerDraining, recoverDrainMayHaveEffect(operation) && !recoverStepLeftPending(operation, recoverRegisterStep)
}

// recoverDrainMayHaveEffect reports whether the drain has an outcome other
// than a definite "nothing changed". A running drain has no outcome yet: its
// server stays degraded, which is not routable either, and the next run or a
// controller restart records it as unknown. A failed step was never sent; a
// Reconcile that fails or retries a drain would have to change this.
func recoverDrainMayHaveEffect(operation store.OperationRecord) bool {
	switch operationStep(operation, recoverDrainStep).Status {
	case protocolstate.StepWaiting, protocolstate.StepOutcomeUnknown:
		return true
	case protocolstate.StepSucceeded:
		return !recoverDrainRejected(operation)
	}
	return false
}

// recoverDrainRejected reports whether the proxy definitely rejected the
// drain of the exact planned backend, so the drain changed nothing.
func recoverDrainRejected(operation store.OperationRecord) bool {
	drain, bound := recoverProxyOutput(operation, recoverDrainStep)
	return bound && drain.RequestOutcome == "rejected"
}

func projectRecoverFromDraining(operation store.OperationRecord) (protocolstate.ServerState, bool) {
	if operation.Status == protocolstate.OperationFailed {
		return protocolstate.ServerFailed, true
	}
	return protocolstate.ServerStopping, recoverStepLeftPending(operation, recoverRestartStep)
}

func projectRecoverFromStopping(operation store.OperationRecord) (protocolstate.ServerState, bool) {
	if operation.Status == protocolstate.OperationFailed {
		return protocolstate.ServerFailed, true
	}
	_, completed := recoverRestartOutputOf(operation)
	return protocolstate.ServerStopped, completed
}

// projectRecoverFromStopped starts the server once the new runtime is
// inspected. The protocol has no stopped -> failed transition, so a
// failure here keeps the server stopped for an operator.
func projectRecoverFromStopped(operation store.OperationRecord) (protocolstate.ServerState, bool) {
	return protocolstate.ServerStarting, recoverStepLeftPending(operation, recoverVerifyRuntimeStep)
}

func projectRecoverFromStarting(operation store.OperationRecord) (protocolstate.ServerState, bool) {
	if operation.Status == protocolstate.OperationFailed {
		return protocolstate.ServerFailed, true
	}
	return protocolstate.ServerValidating, recoverStepLeftPending(operation, recoverReadinessStep)
}

func projectRecoverFromValidating(operation store.OperationRecord) (protocolstate.ServerState, bool) {
	if operation.Status == protocolstate.OperationFailed {
		return protocolstate.ServerDegraded, true
	}
	return protocolstate.ServerReady, recoverStepLeftPending(operation, recoverRegisterStep)
}
