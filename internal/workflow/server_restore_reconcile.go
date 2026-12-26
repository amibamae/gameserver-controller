package workflow

import (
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

// restoreInspectionFollowsDispatch bounds an inspection of the restored data by
// the attempt that made it. The step keeps the start of its first attempt, so
// a repeated one is bounded as a repeated readiness check is, with the same
// limit: see readinessDispatch.
func restoreInspectionFollowsDispatch(step store.OperationStep, observedAt string) bool {
	step.StartedAt = readinessDispatch(step)
	return observationIsFreshForStep(observedAt, step)
}

// RetryInterruptedRead keeps a read that a controller stop cut short, so the
// restarted controller repeats it, as it does after a crash, instead of
// failing the restore.
func (*ServerRestoreWorkflow) RetryInterruptedRead(_ store.OperationRecord, step store.OperationStep) bool {
	_, read := restoreReadStep(step)
	return read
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
