package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// stopStepCheck rechecks one planned server.stop step against the stored
// server and the evidence of the steps before it.
type stopStepCheck func(store.OperationRecord, store.LogicalServer) error

var stopStepChecks = map[string]stopStepCheck{
	stopInspectInstanceStep: checkStopInspectInstance,
	stopInspectUnitStep:     checkStopInspectUnit,
	stopSaveGameStep:        checkStopSaveGame,
	stopRuntimeStep:         checkStopRuntime,
}

func (w *ServerStopWorkflow) CheckPreconditions(ctx context.Context, operation store.OperationRecord, step store.OperationStep) error {
	server, err := w.plannedStopServer(ctx, operation)
	if err != nil {
		return err
	}
	check, supported := stopStepChecks[step.StepID]
	if !supported {
		return fmt.Errorf("unsupported server.stop step %q", step.StepID)
	}
	if err := w.checkStopNeedsNoDrain(ctx, operation, server); err != nil {
		return err
	}
	return check(operation, server)
}

// plannedStopServer returns the stored server when the stop's plan is still
// bound to its current instance.
func (w *ServerStopWorkflow) plannedStopServer(ctx context.Context, operation store.OperationRecord) (store.LogicalServer, error) {
	if ctx == nil || w == nil || operation.OperationType != "server.stop" || operation.ProtocolVersion != w.schemas.ProtocolVersion() {
		return store.LogicalServer{}, errors.New("server.stop operation and context are required")
	}
	server, err := loadPreconditionServer(ctx, w.servers, operation)
	if err != nil {
		return store.LogicalServer{}, err
	}
	if !stepBindsRef(operationStep(operation, stopInspectInstanceStep).Input, "instance_ref", server.InstanceRef) {
		return store.LogicalServer{}, errors.New("server.stop plan is not bound to the current managed instance")
	}
	return server, nil
}

// checkStopNeedsNoDrain repeats the planning check, because the controller
// may have restarted with this server behind a proxy after the stop was
// accepted.
func (w *ServerStopWorkflow) checkStopNeedsNoDrain(ctx context.Context, operation store.OperationRecord, server store.LogicalServer) error {
	var parameters serverStopParameters
	if err := json.Unmarshal(operation.RequestSnapshot.Parameters, &parameters); err != nil {
		return errors.New("decode accepted server.stop parameters")
	}
	if !parameters.drainRequested() {
		return nil
	}
	profile, err := resolveTrustedProfile(ctx, server, w.profiles.ResolveServerStop, validateStopProfile, "stop")
	if err != nil {
		return err
	}
	if profile.ProxyRouted {
		return errStopDrainUnsupported
	}
	return nil
}

func checkStopInspectInstance(_ store.OperationRecord, server store.LogicalServer) error {
	if !stopPlanRule.startsFrom(server.LifecycleState) {
		return errors.New("server must remain ready or degraded until the exact provider instance is inspected")
	}
	return nil
}

func checkStopInspectUnit(operation store.OperationRecord, server store.LogicalServer) error {
	if !stopPlanRule.startsFrom(server.LifecycleState) || !stepSucceeded(operation, stopInspectInstanceStep) {
		return errors.New("runtime inspection requires the ready or degraded server and successful provider inspection")
	}
	if !instanceObservedActive(operation, stopInspectInstanceStep, server.InstanceRef) {
		return errors.New("runtime inspection requires the exact provider instance to be active")
	}
	return nil
}

func checkStopSaveGame(operation store.OperationRecord, server store.LogicalServer) error {
	if !stopPlanRule.startsFrom(server.LifecycleState) || !stepSucceeded(operation, stopInspectUnitStep) {
		return errors.New("game save requires a ready or degraded server and successful runtime inspection")
	}
	if !instanceObservedActive(operation, stopInspectInstanceStep, server.InstanceRef) {
		return errors.New("game save requires the exact provider instance to remain active")
	}
	if !stopUnitObservedRunning(operation) {
		return errors.New("game save requires the exact execution unit to be running")
	}
	return nil
}

func checkStopRuntime(operation store.OperationRecord, server store.LogicalServer) error {
	if server.LifecycleState != protocolstate.ServerStopping || !stepSucceeded(operation, stopSaveGameStep) || !gameSaveConfirmed(operation) {
		return errors.New("graceful stop requires a confirmed game save and stopping lifecycle state")
	}
	if !sameStopStepReference(operation, stopInspectUnitStep, stopRuntimeStep, "unit_ref") {
		return errors.New("graceful stop must target the exact inspected execution unit")
	}
	return nil
}

func (w *ServerStopWorkflow) HandlePreconditionFailure(_ context.Context, operation store.OperationRecord, step store.OperationStep, cause error) (Resolution, error) {
	if errors.Is(cause, errStopDrainUnsupported) && step.StepID != stopRuntimeStep {
		return preconditionUnmet(operation.OperationID, "The server is now behind a proxy whose drain is not integrated; no game save or stop call was issued."), nil
	}
	message, proven := stopPreconditionFailure(operation, step.StepID)
	if !proven {
		return Resolution{State: ResolutionNeedsOperator}, nil
	}
	return preconditionUnmet(operation.OperationID, message), nil
}

// stopPreconditionFailure reports whether stored, target-bound evidence
// proves the step's precondition unmet, and the message to record.
func stopPreconditionFailure(operation store.OperationRecord, stepID string) (string, bool) {
	switch stepID {
	case stopInspectUnitStep, stopSaveGameStep:
		return stopInactiveTargetFailure(operation, stepID)
	case stopRuntimeStep:
		if gameSaveRejected(operation) {
			return "The game adapter rejected its shutdown save; the execution unit was not stopped.", true
		}
	}
	return "", false
}

// stopInactiveTargetFailure reports that the exact provider instance, or for the
// game save the exact execution unit, was seen in any state but the one the next
// step needs. The stop never repeats those inspections, so waiting could not
// help, and only read-only steps run before this is checked.
func stopInactiveTargetFailure(operation store.OperationRecord, stepID string) (string, bool) {
	observation, observed := plannedInstanceObservation(operation, stopInspectInstanceStep)
	if !observed {
		return "", false
	}
	if observation.State != "active" {
		if instanceDefinitivelyInactive(observation.State) {
			return "The exact provider instance is not active; no game-save or runtime-stop call was issued.", true
		}
		return "The exact provider instance was not confirmed active; no game-save or runtime-stop call was issued.", true
	}
	if stepID != stopSaveGameStep {
		// Kept verbatim: an active instance before runtime inspection has
		// always been recorded as a terminal failure with an empty message.
		return "", true
	}
	return stopUnitNotRunningFailure(operation)
}

func stopUnitNotRunningFailure(operation store.OperationRecord) (string, bool) {
	runtime, err := stopUnitInspectOutput(operation, stopInspectUnitStep)
	if err != nil || !equalJSON(runtime.UnitRef, stopUnitRef(operation)) {
		return "", false
	}
	switch runtime.State {
	case "running":
		return "", false
	case "absent", "stopped", "failed":
		return "The exact execution unit is not running; no game-save or stop call was issued.", true
	}
	return "The exact execution unit was not confirmed running; no game-save or stop call was issued.", true
}
