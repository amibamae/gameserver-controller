package workflow

import (
	"context"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// InterruptedReadRetrier lets a definition keep a read-only step that failed
// because the controller was stopping. The engine then writes nothing, so the
// step stays running exactly as a crash leaves it, and the next run
// reconciles it. Without this, such a failure fails the operation.
type InterruptedReadRetrier interface {
	RetryInterruptedRead(store.OperationRecord, store.OperationStep) bool
}

// InterruptedLastReadFailer lets an InterruptedReadRetrier fail the operation
// when the interrupted read has used its last attempt. The next run cannot
// repeat such a read and would hold the operation for an operator.
type InterruptedLastReadFailer interface {
	FailInterruptedLastRead() bool
}

// leaveInterruptedRead reports whether a call that failed, or was refused
// before dispatch, is a read-only step that the run's end cut short and that
// the definition keeps for the next run. A failure while the run is still
// live, such as the step deadline, does not qualify.
func (e *Engine) leaveInterruptedRead(ctx context.Context, record store.OperationRecord, step store.OperationStep, definition Definition, capability adapter.Capability) bool {
	retrier, ok := definition.(InterruptedReadRetrier)
	if !ok || capability.Mutating || ctx.Err() == nil {
		return false
	}
	if step.Attempt >= e.maxStepAttempts && failsInterruptedLastRead(definition) {
		return false
	}
	return retrier.RetryInterruptedRead(record, step)
}

func failsInterruptedLastRead(definition Definition) bool {
	failer, ok := definition.(InterruptedLastReadFailer)
	return ok && failer.FailInterruptedLastRead()
}
