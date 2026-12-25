package workflow

import (
	"context"
	"errors"
	"fmt"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// backupRefusal is a step that stored evidence proves cannot run, as
// reported to the operator.
type backupRefusal struct {
	category         string
	message          string
	operatorRequired bool
}

// HandlePreconditionFailure fails the backup, which releases the server
// lock, only when it is proven that the step cannot run. Everything
// else waits for an operator.
func (w *ServerBackupWorkflow) HandlePreconditionFailure(_ context.Context, operation store.OperationRecord, step store.OperationStep, cause error) (Resolution, error) {
	refusal, proven := backupPreconditionRefusal(operation, step, cause)
	if !proven {
		return Resolution{State: ResolutionNeedsOperator}, nil
	}
	return Resolution{State: ResolutionDefinitiveError, Error: protocolError("core.safety.backup_precondition_unmet", refusal.category,
		refusal.message, operation.OperationID, false, "inspect_operation", refusal.operatorRequired)}, nil
}

// backupEvidenceGone reports a backup whose evidence was not found in staging
// before every check had used it.
const backupEvidenceGone = "The evidence of this backup was not found in staging, so the backup cannot be verified and must not be used."

func backupPreconditionRefusal(operation store.OperationRecord, step store.OperationStep, cause error) (backupRefusal, bool) {
	if step.StepID == backupStartRuntimeStep && startNeverIssued(step, cause) {
		return blockedBackup(startWithoutRuntimeIdentity), true
	}
	if backupEvidenceLost(operation, step, cause) {
		return blockedBackup(backupEvidenceGone), true
	}
	return backupStepRefusal(operation, step.StepID)
}

// backupEvidenceLost reports whether step was refused with cause because
// evidence was not found in staging, while no call of the step can have changed
// anything: it only reads, or it was never sent. A unit start that was sent
// before still waits for an operator. Its server is already starting, from
// where a failed backup could only leave it failed, and a failed server
// accepts no new backup.
func backupEvidenceLost(operation store.OperationRecord, step store.OperationStep, cause error) bool {
	var gone stagedEvidenceGoneError
	return errors.As(cause, &gone) && (step.Attempt == 0 || backupReadOnlyStep(operation, step.StepID))
}

func backupStepRefusal(operation store.OperationRecord, stepID string) (backupRefusal, bool) {
	switch stepID {
	case backupInspectRuntimeStep:
		return blockedBackup("The exact provider instance is not active; the backup changed nothing."), backupInstanceProvenInactive(operation)
	case backupDescribeDataStep:
		return blockedBackup("The exact execution unit was not confirmed running, so the game cannot save; the backup changed nothing."), backupRuntimeNotRunning(operation)
	case backupStopRuntimeStep:
		return blockedBackup("The game adapter rejected the backup save; the runtime was not stopped."), backupSaveRejected(operation)
	case backupStartRuntimeStep:
		return blockedBackup("Game-specific backup validation did not confirm every required check."), backupValidationRejected(operation)
	}
	return backupDataSetRefusal(operation, stepID)
}

func blockedBackup(message string) backupRefusal {
	return backupRefusal{category: "safety_blocked", message: message}
}

// backupDataSetRefusal reports the rejection that stops a data set's
// capture, upload or readback.
func backupDataSetRefusal(operation store.OperationRecord, stepID string) (backupRefusal, bool) {
	if dataSet, ok := backupDataSetForOperation(operation, stepID, "capture"); ok {
		return blockedBackup(fmt.Sprintf("The game adapter rejected backup preparation for data set %q.", dataSet.DataSetID)), backupPreparationRejected(operation)
	}
	if dataSet, ok := backupDataSetForOperation(operation, stepID, "upload"); ok {
		return blockedBackup(fmt.Sprintf("The game adapter rejected capture of data set %q.", dataSet.DataSetID)), backupCaptureRejected(operation, dataSet.DataSetID)
	}
	dataSet, ok := backupDataSetForOperation(operation, stepID, "readback")
	if !ok {
		return backupRefusal{}, false
	}
	put, err := backupPutOutput(operation, dataSet.DataSetID)
	return backupRefusal{category: "provider_failure", operatorRequired: true,
		message: fmt.Sprintf("Storage confirmed that data set %q was not uploaded.", dataSet.DataSetID)}, err == nil && put.UploadState == "not_uploaded"
}

// backupInstanceProvenInactive reports whether the backup's own inspection
// shows the exact instance in a state that cannot serve the runtime. Only
// read-only steps run before this is checked.
func backupInstanceProvenInactive(operation store.OperationRecord) bool {
	observation, observed := plannedInstanceObservation(operation, backupInspectInstanceStep)
	return observed && instanceDefinitivelyInactive(observation.State)
}

// backupRuntimeNotRunning reports whether the backup's own inspection of the
// exact unit of a ready or degraded server found any state but running. The
// backup never repeats that inspection, so waiting could not help, and only
// read-only steps run before this is checked. A stopped server found running
// is different: its data may have changed, so that waits for an operator.
func backupRuntimeNotRunning(operation store.OperationRecord) bool {
	runtime, err := backupRuntimeInspection(operation, backupInspectRuntimeStep)
	if err != nil || !backupInitiallyActive(operation) ||
		!stepBindsRef(operationStep(operation, backupInspectRuntimeStep).Input, "unit_ref", runtime.UnitRef) {
		return false
	}
	return runtime.State != "running"
}
