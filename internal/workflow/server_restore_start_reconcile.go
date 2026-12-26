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
// except that it takes a running unit for a completed start only if the unit
// was seen down after the restore write.
//
// The restore has just replaced the world. A process that began before the
// write finished still holds the old world and later saves it over the restored
// one, and an inspection does not report since when a runtime runs. Once the
// unit was seen down after the write, every later process loaded the restored
// world, however long ago that was and whoever started it. A plan from before
// that check existed has no such evidence, so its running unit is held.
//
// A unit that is down again is started again, on the same evidence.
func restoreStartResolution(operation store.OperationRecord, step store.OperationStep, observation executionUnitInspection) Resolution {
	resolution := startUnitResolution(operation, step, observation)
	switch resolution.State {
	case ResolutionCompleted:
		if restoreUnitSeenDown(operation) {
			return resolution
		}
		return Resolution{State: ResolutionNeedsOperator, ExternalOperationRef: step.ExternalOperationRef}
	case ResolutionDefinitiveError:
		resolution.Error = protocolError("core.execution.unit_failed", "provider_failure",
			"The exact execution unit is confirmed failed after the restore tried to start it. The restored data was verified before that and may have changed since.",
			operation.OperationID, false, "operator_review", true)
	}
	return resolution
}

// restoreUnitSeenDown reports whether the planned check after the restore write
// found the unit that is to be started stopped or absent. The age of that
// observation does not matter here: only its order after the write does.
func restoreUnitSeenDown(operation store.OperationRecord) bool {
	unit, err := restoreRuntimeInspection(operation, restoreVerifyStoppedStep)
	if err != nil || (unit.State != "stopped" && unit.State != "absent") {
		return false
	}
	return equalJSON(unit.UnitRef, stepUnitRef(operationStep(operation, restoreStartStep))) &&
		restoreInspectionFollowsDispatch(operationStep(operation, restoreVerifyStoppedStep), unit.ObservedAt)
}

// restoreUnitNotRuledOut reports whether the plan looks at the unit after the
// write and has not seen it down.
func restoreUnitNotRuledOut(operation store.OperationRecord) bool {
	return restoreChecksUnitAfterWrite(operation) && !restoreUnitSeenDown(operation)
}

// restoreChecksUnitAfterWrite is false for a plan stored before the check
// existed, and for a restore that leaves the unit stopped.
func restoreChecksUnitAfterWrite(operation store.OperationRecord) bool {
	return operationStep(operation, restoreVerifyStoppedStep).StepID != ""
}

func checkRestoreVerifyStopped(_ context.Context, w *ServerRestoreWorkflow, check restorePrecondition) error {
	if check.server.LifecycleState != protocolstate.ServerRestoring ||
		!restoreInspectionSucceeded(check.operation, w.schemas, check.parameters.BackupID, check.server) {
		return errors.New("the unit check after a restore requires a verified restore")
	}
	return nil
}

var (
	errRestoreUnitNotDown  = errors.New("runtime start requires the exact unit to be seen stopped after the restore write")
	errRestoreUnitCheckOld = errors.New("runtime start requires a recent check that the exact unit is stopped")
)

// checkRestoreUnitDown requires the unit to have been seen down after the
// write, by a check that is recent when the start is first dispatched. A
// repeated start relies on the same check at any age: it is sent only after a
// new inspection found the unit down again.
func (w *ServerRestoreWorkflow) checkRestoreUnitDown(check restorePrecondition) error {
	if !restoreChecksUnitAfterWrite(check.operation) {
		return nil
	}
	if !restoreUnitSeenDown(check.operation) {
		return errRestoreUnitNotDown
	}
	observedAt := stepFieldString(operationStep(check.operation, restoreVerifyStoppedStep).Output, "observed_at")
	if check.step.Attempt == 0 && !observationIsCurrent(observedAt, w.assertionTTL, time.Now().UTC()) {
		return errRestoreUnitCheckOld
	}
	return nil
}

// refusedRestoreStart ends a restore whose unit start was refused before it was
// ever sent. That releases the server, which is failed; the unit keeps running
// if it runs. The next restore writes only once it is seen stopped.
func refusedRestoreStart(operationID string, step store.OperationStep, cause error) (Resolution, bool) {
	if step.StepID != restoreStartStep || step.Attempt != 0 {
		return Resolution{}, false
	}
	refuse := func(code, message string) (Resolution, bool) {
		return Resolution{State: ResolutionDefinitiveError, Error: protocolError(code, "safety_blocked", message, operationID, false, "inspect_operation", true)}, true
	}
	switch {
	case errors.Is(cause, errRestoreUnitNotDown):
		return refuse("core.restore.runtime_not_stopped", "The exact target unit was not seen stopped after the restore write. A runtime from before the write may save its old data over the restored data. No runtime start was issued.")
	case errors.Is(cause, errRestoreUnitCheckOld):
		return refuse("core.restore.runtime_check_expired", "The exact target unit was seen stopped after the restore write, but too long ago to start it now. The restored data was verified. No runtime start was issued.")
	default:
		return Resolution{}, false
	}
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
