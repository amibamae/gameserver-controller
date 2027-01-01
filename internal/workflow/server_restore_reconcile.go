package workflow

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// restoreRead is a planned step that only observes, so that repeating it
// changes nothing.
type restoreRead struct {
	capability string
	// repeatedIn is the one server state in which a repeated attempt may run:
	// the state that claiming the first attempt left behind. It is empty for
	// the reads before the restore write. Claiming one of those moves nothing,
	// so the server is still stopped or failed, as it was when the restore was
	// planned. The operation does not record which of the two that was.
	repeatedIn protocolstate.ServerState
}

var restoreReads = map[string]restoreRead{
	restoreInspectInstanceStep: {capability: "hosting.instance.inspect"},
	restoreCompatibilityStep:   {capability: "game.compatibility.check"},
	restoreInspectRuntimeStep:  {capability: "execution.unit.inspect"},
	restoreInspectStep:         {"game.restore.inspect", protocolstate.ServerRestoring},
	restoreVerifyStoppedStep:   {"execution.unit.inspect", protocolstate.ServerRestoring},
	restoreVerifyRuntimeStep:   {"execution.unit.inspect", protocolstate.ServerStarting},
	restoreReadinessStep:       {"game.readiness.check", protocolstate.ServerValidating},
}

// restoreReadStep returns the read that step is. A step that names a read but
// calls another capability is not one.
func restoreReadStep(step store.OperationStep) (restoreRead, bool) {
	if isRestoreReadback(step) {
		return restoreRead{capability: step.CapabilityName}, true
	}
	read, planned := restoreReads[step.StepID]
	return read, planned && step.CapabilityName == read.capability
}

// repeatableRestoreRead reports whether a read without a recorded reply may be
// sent again. Repeating it changes nothing, but the outage that cut it short
// gives a process from before the restore write time to save its old world over
// the restored one. Only a plan that checks the unit after the write notices
// that. In any other plan nothing after the write is repeated.
func repeatableRestoreRead(operation store.OperationRecord, step store.OperationStep) bool {
	read, ok := restoreReadStep(step)
	return ok && (read.repeatedIn == "" || restorePlanChecksUnit(operation))
}

// checkRepeatedRestoreRead requires the server to be where the first attempt
// of a read left it. The store keeps an unclaimed step at attempt zero, so a
// later attempt gets here only after Reconcile allowed the repeat.
func checkRepeatedRestoreRead(step store.OperationStep, state protocolstate.ServerState) error {
	read, ok := restoreReadStep(step)
	if !ok || step.Attempt == 0 {
		return nil
	}
	if read.repeatedIn == "" {
		if !stoppedOrFailedLifecycle(state) {
			return errors.New("a repeated read before the restore write requires a server that is still stopped or failed")
		}
		return nil
	}
	if state != read.repeatedIn {
		return fmt.Errorf("repeated restore step %q requires the server to be %s", step.StepID, read.repeatedIn)
	}
	return nil
}

// restoreInspectionSucceeded reports whether the recorded inspection proves
// that this operation's restore call put the backup on the exact target.
func restoreInspectionSucceeded(operation store.OperationRecord, schemas schemaRuntime, backupID string, server store.LogicalServer) bool {
	step := operationStep(operation, restoreInspectStep)
	if step.Status != protocolstate.StepSucceeded || schemas.ValidateJSON("urn:gameserver-controller:"+schemas.ProtocolVersion()+":game:restore-output", step.Output) != nil {
		return false
	}
	var output restoreGameResult
	if json.Unmarshal(step.Output, &output) != nil || output.BackupID != backupID || output.Outcome != "restored" {
		return false
	}
	if !restoreInspectionNamesTarget(operation, output, server) || !restoreInspectionNamesCall(operationStep(operation, restoreApplyStep), output) {
		return false
	}
	if !restoreInspectionFollowsDispatch(step, output.ObservedAt) || !restoreValidationChecksCurrentAt(output.ValidationChecks, output.ObservedAt, maxReadinessAssertionTTL) {
		return false
	}
	return restoreInspectionChecksPass(operation, output.ValidationChecks)
}

// restoreInspectionNamesTarget requires the planned target, which is still the
// server's, and the data generation of this operation.
func restoreInspectionNamesTarget(operation store.OperationRecord, output restoreGameResult, server store.LogicalServer) bool {
	planned := stepField(operationStep(operation, restoreApplyStep).Input, "target")
	if output.EnvironmentID != server.EnvironmentID || output.TargetGenerationID != restoreDataGeneration(operation.OperationID) {
		return false
	}
	return restoreTargetMatches(planned, server) && equalJSON(planned, output.Target)
}

// restoreInspectionNamesCall requires the execution and the source data that
// the restore call itself reported.
func restoreInspectionNamesCall(apply store.OperationStep, output restoreGameResult) bool {
	var applied restoreGameResult
	if json.Unmarshal(apply.Output, &applied) != nil || !equalJSON(output.RestoreExecutionRef, stepField(apply.Output, "restore_execution_ref")) {
		return false
	}
	return output.SourceGenerationID != "" && output.SourceGenerationID == applied.SourceGenerationID
}

func restoreInspectionChecksPass(operation store.OperationRecord, checks []restoreValidationCheck) bool {
	for _, item := range checks {
		if item.Result != "pass" {
			return false
		}
	}
	return restoreRequiredChecksPass(checks, restoreRequiredChecks(operation))
}

// restoreInspectionFollowsDispatch bounds an inspection after the restore write
// by the attempt that made it. The step keeps the start of its first attempt, so
// a repeated one is bounded as a repeated readiness check is, with the same
// limit: see readinessDispatch.
func restoreInspectionFollowsDispatch(step store.OperationStep, observedAt string) bool {
	step.StartedAt = readinessDispatch(step)
	return observationIsFreshForStep(observedAt, step)
}

// RetryInterruptedRead keeps a read that a controller stop cut short, so the
// restarted controller repeats it, as it does after a crash, instead of
// failing the restore.
func (*ServerRestoreWorkflow) RetryInterruptedRead(operation store.OperationRecord, step store.OperationStep) bool {
	return repeatableRestoreRead(operation, step)
}

// FailInterruptedLastRead is true because no operator can resume a held
// restore, while a failed one releases its server. After the write that server
// is failed and its data unknown, so it never looks intact. Before the write,
// nothing has changed.
//
// This settles only a controller stop in the last attempt of a read. A restore
// is still held when a crash ends that attempt, or when a precondition then
// refuses to continue, for example because the approval expired or the backup
// record cannot be resolved.
func (*ServerRestoreWorkflow) FailInterruptedLastRead() bool { return true }

var _ InterruptedReadRetrier = (*ServerRestoreWorkflow)(nil)
var _ InterruptedLastReadFailer = (*ServerRestoreWorkflow)(nil)
