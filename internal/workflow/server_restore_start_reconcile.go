package workflow

import (
	"context"
	"encoding/json"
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
// Anything but a current answer about that unit waits for an operator, and so does
// a plan that did not check the unit after the write: see repeatableRestoreRead.
func (w *ServerRestoreWorkflow) reconcileRestoreStart(ctx context.Context, operation store.OperationRecord, step store.OperationStep) Resolution {
	needsOperator := Resolution{State: ResolutionNeedsOperator, ExternalOperationRef: step.ExternalOperationRef}
	inspect := operationStep(operation, restoreVerifyRuntimeStep)
	if w == nil || !liveContext(ctx) || !restorePlanChecksUnit(operation) || !pinnedUnitInspect(inspect, step) {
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
// was confirmed down after the restore write.
//
// The restore has just replaced the world. A process that began before the
// write finished still holds the old world and later saves it over the restored
// one, and an inspection does not report since when a runtime runs. Once the
// unit was confirmed down after the write, no process from before that check
// still runs, however long ago it was, so whoever started the unit since then
// started it on the world that was on disk. The check does not show that an
// older process left that world alone before it went down: see
// restoreUnitCheckWindow.
//
// A unit that is down again is started again, on the same evidence.
func restoreStartResolution(operation store.OperationRecord, step store.OperationStep, observation executionUnitInspection) Resolution {
	resolution := startUnitResolution(operation, step, observation)
	switch resolution.State {
	case ResolutionCompleted:
		if restoreUnitSeenDown(operation) && restoreUnitCheckInTime(operation) {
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

// restorePlanChecksUnit reports whether the plan checks the unit after the
// restore write. Plans stored before that check existed do not.
func restorePlanChecksUnit(operation store.OperationRecord) bool {
	return operationStep(operation, restoreVerifyStoppedStep).StepID != ""
}

// restoreUnitSeenDown reports whether the planned check after the restore write
// found the exact unit stopped or absent.
func restoreUnitSeenDown(operation store.OperationRecord) bool {
	unit, err := restoreRuntimeInspection(operation, restoreVerifyStoppedStep)
	if err != nil || (unit.State != "stopped" && unit.State != "absent") {
		return false
	}
	return restorePlannedUnit(operation, unit.UnitRef) &&
		restoreInspectionFollowsDispatch(operationStep(operation, restoreVerifyStoppedStep), unit.ObservedAt)
}

// restorePlannedUnit reports whether unitRef is the unit that the plan inspected
// before the write and, when the plan starts one, the unit that it starts.
func restorePlannedUnit(operation store.OperationRecord, unitRef json.RawMessage) bool {
	if !equalJSON(unitRef, stepUnitRef(operationStep(operation, restoreInspectRuntimeStep))) {
		return false
	}
	start := operationStep(operation, restoreStartStep)
	return start.StepID == "" || equalJSON(unitRef, stepUnitRef(start))
}

// restoreUnitCheckWindow is how long after the restore write the unit must have
// been seen down.
//
// A process that ran during the write may save its old world over the restored
// one while it stops, and then it is seen down like any other. An inspection does
// not report since when a unit is down, so a late check cannot tell. The window
// keeps a quick controller restart working and refuses a long outage. A process
// that stops within the window, before the check, is not noticed.
const restoreUnitCheckWindow = 60 * time.Second

// restoreUnitCheckInTime compares the times at which the controller recorded the
// write as finished and the check as answered, so the adapter's clock does not
// matter. The unit was observed before its reply was recorded. A check that
// Reconcile repeated has the later time of the repeated reply. A check recorded
// before the write finished proves nothing about it.
//
// Known limits:
//   - restoreInspectionFollowsDispatch lets an observation precede the dispatch of
//     the check by the clock-skew allowance, so one from the last 30 seconds of the
//     write can pass.
//   - A write that was settled by Reconcile is recorded as finished only then,
//     however long ago it ended.
//   - The store never records a time before the last one, so a controller clock that
//     was set back makes an outage look shorter than it was.
func restoreUnitCheckInTime(operation store.OperationRecord) bool {
	written, checked := operationStep(operation, restoreApplyStep).CompletedAt, operationStep(operation, restoreVerifyStoppedStep).CompletedAt
	if written == nil || checked == nil {
		return false
	}
	return !checked.Before(*written) && !checked.After(written.Add(restoreUnitCheckWindow))
}

func checkRestoreVerifyStopped(_ context.Context, w *ServerRestoreWorkflow, check restorePrecondition) error {
	if check.server.LifecycleState != protocolstate.ServerRestoring ||
		!restoreApplySucceeded(check.operation, w.schemas, check.parameters.BackupID, check.server) {
		return errors.New("the unit check after a restore requires an exact completed restore call")
	}
	return nil
}

// checkRestoreUnitDown requires the unit to have been confirmed down after the
// write. A plan stored before that check existed has no evidence to require, and
// none of its steps after the write is repeated.
func checkRestoreUnitDown(operation store.OperationRecord) error {
	if !restorePlanChecksUnit(operation) {
		return nil
	}
	if !restoreUnitSeenDown(operation) {
		return errRestoreUnitNotDown
	}
	if !restoreUnitCheckInTime(operation) {
		return errRestoreUnitCheckLate
	}
	return nil
}

var (
	errRestoreStartUnverified = errors.New("runtime start requires an explicitly requested and verified restore")
	errRestoreUnitNotDown     = errors.New("the exact unit was not seen stopped after the restore write")
	errRestoreUnitCheckLate   = errors.New("the exact unit was not seen stopped soon enough after the restore write")
	errRestoreUnitChanged     = errors.New("a runtime start requires the exact unit of the trusted restore profile")
)

// refusedAfterRestoreWrite ends a restore that a check refused to continue after
// its write, at a step that was never sent. That releases the server, which is
// failed. Its data is unknown unless the restore was proven before. A unit that
// runs keeps running, and the next restore writes only once it is seen stopped.
func refusedAfterRestoreWrite(operationID string, step store.OperationStep, cause error) (Resolution, bool) {
	if step.Attempt != 0 {
		return Resolution{}, false
	}
	refuse := func(code, message string) (Resolution, bool) {
		return Resolution{State: ResolutionDefinitiveError, Error: protocolError(code, "safety_blocked", message, operationID, false, "inspect_operation", true)}, true
	}
	switch {
	case errors.Is(cause, errRestoreUnitNotDown):
		return refuse("core.restore.runtime_not_stopped", "The exact target unit was not seen stopped after the restore write. A runtime from before the write may save its old data over the restored data. No runtime start was issued.")
	case errors.Is(cause, errRestoreUnitCheckLate):
		return refuse("core.restore.runtime_check_late", "The exact target unit was seen stopped, but not within 60 seconds after the restore write. A runtime from before the write may have saved its old data over the restored data before it stopped. No runtime start was issued.")
	case errors.Is(cause, errRestoreUnitChanged):
		return refuse("core.restore.runtime_unit_changed", "The trusted restore profile no longer names the execution unit that this restore planned to start. No runtime start was issued. The restored data was verified, and the server is left failed and unlocked.")
	default:
		return Resolution{}, false
	}
}

// checkRestoreStartAttempt requires the one server state in which this attempt
// of the start may run. Claiming the first attempt moves the server on, so a
// repeated one finds it starting.
func checkRestoreStartAttempt(check restorePrecondition) error {
	if check.step.Attempt == 0 && check.server.LifecycleState != protocolstate.ServerRestoring {
		return errRestoreStartUnverified
	}
	if check.step.Attempt > 0 && check.server.LifecycleState != protocolstate.ServerStarting {
		return fmt.Errorf("repeated restore step %q requires the server to be %s", restoreStartStep, protocolstate.ServerStarting)
	}
	return nil
}
