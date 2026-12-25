package workflow

import "github.com/amibamae/gameserver-controller/internal/store"

// RetryInterruptedRead keeps a read that a controller stop cut short after the
// restart, so the next controller repeats it. Failing the operation there
// would leave a healthy game behind a drained backend, and a new recovery is
// refused while the game is healthy. A read before the drain still fails the
// operation, which has changed nothing.
//
// Readiness must be observed no earlier than its dispatch. The step keeps the
// start time of its first attempt, which already follows the restart, and the
// observation must name the restarted runtime, so the first dispatch is enough.
func (w *ServerRecoverWorkflow) RetryInterruptedRead(operation store.OperationRecord, step store.OperationStep) bool {
	return operation.OperationType == "server.recover" && recoverReadAfterRestart(step.StepID)
}

// recoverReadAfterRestart reports whether stepID only observes the restarted
// game, so repeating it changes nothing.
func recoverReadAfterRestart(stepID string) bool {
	return stepID == recoverVerifyRuntimeStep || stepID == recoverReadinessStep
}
