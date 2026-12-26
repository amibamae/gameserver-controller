package workflow

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

func isRestoreStartCall(operation store.OperationRecord, step store.OperationStep) bool {
	return operation.OperationType == "server.restore" && step.StepID == restoreStartStep && step.CapabilityName == "execution.unit.start"
}

// reconcileRestoreStart settles a unit start without a recorded outcome by
// inspecting the exact unit, through the inspection pinned in the same plan.
// Anything but a current answer about that unit waits for an operator.
func (w *ServerRestoreWorkflow) reconcileRestoreStart(ctx context.Context, operation store.OperationRecord, step store.OperationStep) Resolution {
	needsOperator := Resolution{State: ResolutionNeedsOperator, ExternalOperationRef: step.ExternalOperationRef}
	inspect := operationStep(operation, restoreVerifyRuntimeStep)
	if w == nil || !liveContext(ctx) || !pinnedUnitInspect(inspect, step) {
		return needsOperator
	}
	observation, observed := observeUnit(ctx, w.adapters, w.schemas, unitProbe{
		operation: operation, step: step, inspect: inspect, unitRef: stepUnitRef(step),
		requestID: reconcileRequestID(operation.OperationID, step.StepID, "reconcile-restore-start", step.Attempt),
	})
	if !observed || !observationIsCurrent(observation.ObservedAt, readinessClockSkew, time.Now().UTC()) {
		return needsOperator
	}
	return restoreStartResolution(operation, step, observation)
}

// restoreStartResolution resolves a restore's unit start as server.start does,
// except that it never takes a running unit for the start it asked for.
//
// The restore has just replaced the world. A process that began before the
// write finished still holds the old world and later saves it over the restored
// one. The operation last saw the unit down before the write, and an inspection
// reports which runtime runs but not since when. So a process from before or
// during the write looks the same as the one that this start began.
//
// A unit that is down again is started again. As for a first start, nothing
// shows whether it ran in between.
func restoreStartResolution(operation store.OperationRecord, step store.OperationStep, observation executionUnitInspection) Resolution {
	resolution := startUnitResolution(operation, step, observation)
	switch resolution.State {
	case ResolutionCompleted:
		return Resolution{State: ResolutionNeedsOperator, ExternalOperationRef: step.ExternalOperationRef}
	case ResolutionDefinitiveError:
		resolution.Error = protocolError("core.execution.unit_failed", "provider_failure",
			"The exact execution unit is confirmed failed after the restore tried to start it. The restored data was verified before that and may have changed since.",
			operation.OperationID, false, "operator_review", true)
	}
	return resolution
}

// checkRestoreStartAttempt requires the one server state in which this attempt
// of the start may run. Claiming the first attempt moves the server on, so a
// repeated one finds it starting. By then the controller may have been down for
// long, so the unit must also still be the one in the trusted profile.
func checkRestoreStartAttempt(check restorePrecondition) error {
	if check.step.Attempt == 0 {
		if check.server.LifecycleState != protocolstate.ServerRestoring {
			return errRestoreStartUnverified
		}
		return nil
	}
	if check.server.LifecycleState != protocolstate.ServerStarting {
		return fmt.Errorf("repeated restore step %q requires the server to be %s", restoreStartStep, protocolstate.ServerStarting)
	}
	if !stepBindsRef(check.step.Input, "unit_ref", check.profile.UnitRef) {
		return errors.New("a repeated runtime start requires the exact unit of the trusted restore profile")
	}
	return nil
}

var errRestoreStartUnverified = errors.New("runtime start requires an explicitly requested and verified restore")
