package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"sync"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const restoreReadbackDirection = "adapter_to_controller"

// IssueRestoreReadback stages one object for a running, durable restore read.
// The expected size and digest must match the exact planned storage input.
func (b *FileServerBackupTransferBroker) IssueRestoreReadback(ctx context.Context, operation store.OperationRecord, stepID string, expected ServerBackupStreamExpectation) (adapter.StreamTransfer, error) {
	step := operationStep(operation, stepID)
	if b == nil || !restoreReadbackStep(operation, step, expected, protocolstate.StepRunning) {
		return adapter.StreamTransfer{}, errors.New("running restore storage readback and exact expectation are required")
	}
	if !liveContext(ctx) {
		return adapter.StreamTransfer{}, errors.New("active restore readback context is required")
	}
	transfers, err := b.issueStepStreams(ctx, operation, step, []ServerBackupStreamExpectation{expected}, restoreReadbackDirection)
	if err != nil {
		return adapter.StreamTransfer{}, err
	}
	return transfers[0], nil
}

// OpenRestoreReadback opens bytes only after the recorded read succeeded and
// both the adapter result and the completed staging evidence match that read.
func (b *FileServerBackupTransferBroker) OpenRestoreReadback(ctx context.Context, operation store.OperationRecord, stepID string, expected ServerBackupStreamExpectation) (io.ReadCloser, error) {
	step := operationStep(operation, stepID)
	if b == nil || !restoreReadbackStep(operation, step, expected, protocolstate.StepSucceeded) {
		return nil, errors.New("completed restore storage readback and exact expectation are required")
	}
	if !liveContext(ctx) {
		return nil, errors.New("active restore readback context is required")
	}
	if err := b.validateOperationInput(operation, step, []ServerBackupStreamExpectation{expected}); err != nil {
		return nil, err
	}
	if !restoreReadbackResultMatches(effectiveStepInput(step), step.Output, expected) {
		return nil, errors.New("restore readback result does not match the exact planned object, size and checksum")
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if _, err := b.sweepExpiredLocked(time.Now().UTC()); err != nil {
		return nil, err
	}
	streams := stepStreams{operation: operation, step: step, direction: restoreReadbackDirection, storesBytes: true}
	if err := b.verifyCompletedStream(streams, expected); err != nil {
		return nil, err
	}
	data, _, err := b.streamPaths(operation.OperationID, step.StepID, step.Attempt, expected.DataSetID)
	if err != nil {
		return nil, err
	}
	file, err := os.Open(data)
	if err != nil {
		return nil, err
	}
	return restoreReadbackSource{Reader: file, close: sync.OnceValue(file.Close)}, nil
}

func restoreReadbackStep(operation store.OperationRecord, step store.OperationStep, expected ServerBackupStreamExpectation, status protocolstate.StepStatus) bool {
	if !restoresBackupObjects(operation.OperationType) || operation.OperationID == "" || step.CapabilityName != "storage.object.get" {
		return false
	}
	return streamAttempt(step, status) && verifiableExpectation(expected) && isSHA256(expected.SHA256) && expected.DataSetID == step.StepID
}

// restoresBackupObjects reports whether an operation type may stage the
// objects of an existing backup: a restore, or a provision from a selected
// backup.
func restoresBackupObjects(operationType string) bool {
	return operationType == "server.restore" || operationType == "server.provision"
}

func restoreReadbackResultMatches(input, output json.RawMessage, expected ServerBackupStreamExpectation) bool {
	var result backupGetObservation
	if json.Unmarshal(output, &result) != nil || result.TransferState != "complete" || result.BytesSent == nil {
		return false
	}
	if *result.BytesSent != expected.SizeBytes || result.ComputedChecksum.Algorithm != "sha256" || result.ComputedChecksum.Digest != expected.SHA256 {
		return false
	}
	object := stepField(input, "object_ref")
	return isObject(object) && equalJSON(object, result.ObjectRef)
}

type restoreReadbackSource struct {
	io.Reader
	close func() error
}

// Both the local adapter and engine may close a claimed source.
func (s restoreReadbackSource) Close() error { return s.close() }
