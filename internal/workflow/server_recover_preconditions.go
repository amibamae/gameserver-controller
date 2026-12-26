package workflow

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// recoverRefusal is a precondition failure that stored, target-bound
// evidence proves. HandlePreconditionFailure fails the operation with its
// message; any other precondition error suspends it for an operator.
type recoverRefusal struct{ message string }

func (r *recoverRefusal) Error() string { return r.message }

func refuseRecovery(message string) error { return &recoverRefusal{message: message} }

// recoverCheck is what one step's precondition check reads.
type recoverCheck struct {
	operation store.OperationRecord
	step      store.OperationStep
	server    store.LogicalServer
	workflow  *ServerRecoverWorkflow
}

var recoverStepChecks = map[string]func(recoverCheck) error{
	recoverInspectInstanceStep: checkRecoverInspectInstance,
	recoverHealthStep:          checkRecoverHealth,
	recoverInspectRuntimeStep:  checkRecoverInspectRuntime,
	recoverDrainStep:           checkRecoverDrain,
	recoverSaveStep:            checkRecoverSave,
	recoverRestartStep:         checkRecoverRestart,
	recoverVerifyRuntimeStep:   checkRecoverVerifyRuntime,
	recoverReadinessStep:       checkRecoverReadiness,
	recoverRegisterStep:        checkRecoverRegister,
}

// CheckPreconditions rechecks the server, its instance and all earlier
// evidence immediately before each planned dispatch.
func (w *ServerRecoverWorkflow) CheckPreconditions(ctx context.Context, operation store.OperationRecord, step store.OperationStep) error {
	if ctx == nil || w == nil || operation.OperationType != "server.recover" || operation.ProtocolVersion != w.schemas.ProtocolVersion() {
		return errors.New("server.recover operation and context are required")
	}
	server, err := loadPreconditionServer(ctx, w.servers, operation)
	if err != nil {
		return err
	}
	if !stepBindsRef(operationStep(operation, recoverInspectInstanceStep).Input, "instance_ref", server.InstanceRef) {
		return errors.New("server.recover plan is not bound to the current managed instance")
	}
	check, supported := recoverStepChecks[step.StepID]
	if !supported {
		return fmt.Errorf("unsupported server.recover step %q", step.StepID)
	}
	return check(recoverCheck{operation: operation, step: step, server: server, workflow: w})
}

// HandlePreconditionFailure fails the operation only for a refusal that
// stored evidence proves, and otherwise asks for an operator.
func (w *ServerRecoverWorkflow) HandlePreconditionFailure(_ context.Context, operation store.OperationRecord, _ store.OperationStep, cause error) (Resolution, error) {
	var refusal *recoverRefusal
	if !errors.As(cause, &refusal) {
		return Resolution{State: ResolutionNeedsOperator}, nil
	}
	return preconditionUnmet(operation.OperationID, refusal.message), nil
}

// requireState returns an operator-review error unless the server is in
// one of states.
func requireState(server store.LogicalServer, message string, states ...protocolstate.ServerState) error {
	for _, state := range states {
		if server.LifecycleState == state {
			return nil
		}
	}
	return errors.New(message)
}

const recoverUnchangedState = "server.recover requires the server to remain ready or degraded until the backend is drained"

func checkRecoverInspectInstance(c recoverCheck) error {
	return requireState(c.server, recoverUnchangedState, protocolstate.ServerReady, protocolstate.ServerDegraded)
}

func checkRecoverHealth(c recoverCheck) error {
	if err := requireState(c.server, recoverUnchangedState, protocolstate.ServerReady, protocolstate.ServerDegraded); err != nil {
		return err
	}
	if instanceObservedActive(c.operation, recoverInspectInstanceStep, c.server.InstanceRef) {
		return nil
	}
	if observation, observed := plannedInstanceObservation(c.operation, recoverInspectInstanceStep); observed && instanceDefinitivelyInactive(observation.State) {
		return refuseRecovery("The exact provider instance is not active; server.recover never creates or replaces an instance, and no drain, save or restart was issued.")
	}
	return errors.New("game health check requires the exact provider instance to be active")
}

func checkRecoverInspectRuntime(c recoverCheck) error {
	return requireState(c.server, recoverUnchangedState, protocolstate.ServerReady, protocolstate.ServerDegraded)
}

// checkRecoverDrain is the gate before the first mutation: the game must be
// observed unhealthy or degraded, and the exact unit running a known runtime.
func checkRecoverDrain(c recoverCheck) error {
	if err := requireState(c.server, recoverUnchangedState, protocolstate.ServerReady, protocolstate.ServerDegraded); err != nil {
		return err
	}
	if err := checkRecoveryNeeded(c.operation); err != nil {
		return err
	}
	return checkRecoverRuntimeRunning(c.operation)
}

func checkRecoveryNeeded(operation store.OperationRecord) error {
	health, bound := recoverHealthOutput(operation)
	if !bound {
		return errors.New("game health observation does not name the exact server, instance and release")
	}
	if err := checkRecoverHealthEvidence(operation, health.Health); err != nil {
		return err
	}
	switch health.Health {
	case "unhealthy", "degraded":
		return nil
	case "healthy":
		return refuseRecovery("The game health check reported healthy, so recovery is not needed; no drain, save or restart was issued.")
	}
	return refuseRecovery("The game health check could not establish the server's health; recovery requires an observed unhealthy or degraded result, so no drain, save or restart was issued.")
}

func checkRecoverRuntimeRunning(operation store.OperationRecord) error {
	if _, running := recoverExpectedRuntime(operation); running {
		return nil
	}
	inspection, bound := recoverUnitOutput(operation, recoverInspectRuntimeStep)
	if bound && unitDefinitelyNotRunning(inspection.State) {
		return refuseRecovery("The execution unit is not running; server.recover restarts only a running runtime, so no drain, save or restart was issued.")
	}
	return errors.New("runtime inspection does not show the exact unit, host and release running with a runtime_id")
}

func unitDefinitelyNotRunning(state string) bool {
	switch state {
	case "absent", "stopped", "failed":
		return true
	}
	return false
}

func checkRecoverSave(c recoverCheck) error {
	// A rejected drain leaves the server degraded, so it is refused before the
	// draining state is required.
	if recoverDrainRejected(c.operation) {
		return refuseRecovery("The proxy rejected the backend drain; no game save or restart was issued.")
	}
	if err := requireState(c.server, "game save requires the draining server", protocolstate.ServerDraining); err != nil {
		return err
	}
	if recoverDrainConfirmed(c.operation) {
		return nil
	}
	return errors.New("game save requires the proxy to confirm the exact backend drained and not routable")
}

// checkRecoverRestart allows exactly one restart dispatch, of the exact
// inspected runtime, after a confirmed save of this operation that followed
// the inspection.
func checkRecoverRestart(c recoverCheck) error {
	if c.step.Attempt != 0 {
		return errors.New("server.recover dispatches an in-place restart at most once; an uncertain restart needs an operator")
	}
	if err := requireState(c.server, "restart requires the draining server", protocolstate.ServerDraining); err != nil {
		return err
	}
	save, confirmed := recoverSaveOutput(c.operation)
	expected, running := recoverExpectedRuntime(c.operation)
	if !confirmed || !running || !recoverDrainConfirmed(c.operation) {
		return errors.New("restart requires a confirmed drain, a running inspected runtime and a confirmed game save of this operation")
	}
	if observedBefore(save.SavedAt, mustParseTime(expected.ObservedAt)) {
		return errors.New("restart requires the game save to follow the inspection of the runtime it replaces")
	}
	return checkRestartInputBound(c.operation, c.step, expected.RuntimeID)
}

// mustParseTime parses an RFC 3339 time; an unparseable time is the zero
// time, which observedBefore then compares as a lower bound.
func mustParseTime(raw string) time.Time {
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}
	}
	return parsed
}

// checkRestartInputBound requires the resolved restart input to carry the
// inspected runtime, this operation's save step and its exact output, and
// force false.
func checkRestartInputBound(operation store.OperationRecord, step store.OperationStep, expectedRuntimeID string) error {
	input := step.ResolvedInput
	saveOutput := operationStep(operation, recoverSaveStep).Output
	runtimeBound := equalJSON(stepField(input, "expected_runtime_id"), quotedJSON(expectedRuntimeID))
	saveBound := equalJSON(stepField(input, "save_confirmation"), saveOutput) && equalJSON(stepField(input, "save_step_id"), quotedJSON(recoverSaveStep))
	if !runtimeBound || !saveBound || !equalJSON(stepField(input, "force"), []byte("false")) {
		return errors.New("restart input is not bound to the inspected runtime and this operation's confirmed save")
	}
	return nil
}

func quotedJSON(value string) []byte {
	return []byte(fmt.Sprintf("%q", value))
}

// recoverReadState is the state a read after the restart requires. Dispatching
// the read moves the server on from first, so a repeat finds it in repeated.
func recoverReadState(step store.OperationStep, first, repeated protocolstate.ServerState) protocolstate.ServerState {
	if step.Attempt > 0 {
		return repeated
	}
	return first
}

func checkRecoverVerifyRuntime(c recoverCheck) error {
	if err := requireState(c.server, "runtime verification requires the stopped server after a clean restart", recoverReadState(c.step, protocolstate.ServerStopped, protocolstate.ServerStarting)); err != nil {
		return err
	}
	if _, completed := recoverRestartOutputOf(c.operation); !completed {
		return errors.New("runtime verification requires a completed clean restart to a different runtime")
	}
	return nil
}

func checkRecoverReadiness(c recoverCheck) error {
	if err := requireState(c.server, "game readiness requires the starting server", recoverReadState(c.step, protocolstate.ServerStarting, protocolstate.ServerValidating)); err != nil {
		return err
	}
	if _, fresh := recoverNewRuntime(c.operation); fresh {
		return nil
	}
	inspection, bound := recoverUnitOutput(c.operation, recoverVerifyRuntimeStep)
	expected, _ := recoverExpectedRuntime(c.operation)
	if bound && inspection.RuntimeID == expected.RuntimeID {
		return refuseRecovery("The unit inspection after the restart still reports the previous runtime_id; readiness was not checked and the backend stays drained.")
	}
	if bound && unitDefinitelyNotRunning(inspection.State) {
		return refuseRecovery("The execution unit is not running after the restart; readiness was not checked and the backend stays drained.")
	}
	return errors.New("runtime inspection after the restart does not confirm the restarted runtime running")
}
