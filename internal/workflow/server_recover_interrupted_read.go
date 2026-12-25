package workflow

import (
	"time"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// RetryInterruptedRead keeps a read that a controller stop cut short after the
// restart, so the next controller repeats it. Failing the operation there
// would leave a healthy game behind a drained backend, and a new recovery is
// refused while the game is healthy. A read before the drain still fails the
// operation, which has changed nothing.
//
// Readiness must be observed no earlier than its own dispatch, but the step
// keeps only the start time of its first attempt. recoverStartedRuntime
// therefore bounds a repeated check by the time its reply was recorded.
func (w *ServerRecoverWorkflow) RetryInterruptedRead(operation store.OperationRecord, step store.OperationStep) bool {
	return operation.OperationType == "server.recover" && recoverReadAfterRestart(step.StepID)
}

// recoverReadAfterRestart reports whether stepID only observes the restarted
// game, so repeating it changes nothing.
func recoverReadAfterRestart(stepID string) bool {
	return stepID == recoverVerifyRuntimeStep || stepID == recoverReadinessStep
}

// recoverReadinessDispatch is the earliest time readiness may be observed,
// before the clock-skew allowance. A step keeps the start time of its first
// attempt only. A repeated check was dispatched after that but before its reply
// was recorded, so the recording time is a stricter bound that is always known.
// It also refuses a repeat whose reply is recorded more than readinessClockSkew
// after the observation, even when that observation is fresh.
func recoverReadinessDispatch(step store.OperationStep) *time.Time {
	if step.Attempt > 1 {
		return step.CompletedAt
	}
	return step.StartedAt
}
