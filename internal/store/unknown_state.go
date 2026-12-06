package store

import (
	"errors"
	"fmt"
)

// ErrUnknownState marks a stored record whose lifecycle state, operation
// status or step status is outside the protocol's closed set. Such a record
// is refused like any corrupt one; callers can match this error to report
// core.compatibility.unknown_state (protocol/COMPATIBILITY.md section 5).
var ErrUnknownState = errors.New("unknown protocol state")

// corruptLogicalServer is the error for a stored logical server that fails
// validation.
func corruptLogicalServer(record LogicalServer) error {
	if !knownServerState(record.LifecycleState) {
		return fmt.Errorf("%w: %w: logical server lifecycle state", ErrCorruptStore, ErrUnknownState)
	}
	return fmt.Errorf("%w: invalid logical server record", ErrCorruptStore)
}

// corruptOperation is the error for a stored operation that fails
// validation.
func corruptOperation(record OperationRecord) error {
	if !knownRecordStates(record) {
		return fmt.Errorf("%w: %w: operation or step status", ErrCorruptStore, ErrUnknownState)
	}
	return fmt.Errorf("%w: invalid stored operation", ErrCorruptStore)
}

// knownRecordStates reports whether the operation status and every step
// status are protocol values.
func knownRecordStates(record OperationRecord) bool {
	if !knownOperationStatus(record.Status) {
		return false
	}
	for _, step := range record.Steps {
		if !knownStepStatus(step.Status) {
			return false
		}
	}
	return true
}
