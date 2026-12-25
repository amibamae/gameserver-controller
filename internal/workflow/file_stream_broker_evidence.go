package workflow

import (
	"context"
	"errors"
	"os"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// stepStreams identifies the streams of one step attempt being verified.
type stepStreams struct {
	operation   store.OperationRecord
	step        store.OperationStep
	direction   string
	storesBytes bool
}

func completedBackupStreamStep(
	ctx context.Context, operation store.OperationRecord, step store.OperationStep,
	expectations []ServerBackupStreamExpectation,
) bool {
	return liveContext(ctx) && backupStreamOperation(operation) &&
		streamAttempt(step, protocolstate.StepSucceeded) && len(expectations) > 0
}

func runningInvocationStream(operation store.OperationRecord, step store.OperationStep, expectation ServerBackupStreamExpectation) bool {
	return operation.OperationType == "server.backup" && step.Status == protocolstate.StepRunning &&
		step.Attempt >= 1 && expectation.DataSetID != ""
}

// verifyCompletedStreams checks each expectation in order: its bounds, that
// its data set is new, then its completion evidence.
func (b *FileServerBackupTransferBroker) verifyCompletedStreams(streams stepStreams, expectations []ServerBackupStreamExpectation) error {
	seen := make(map[string]struct{}, len(expectations))
	for _, expectation := range expectations {
		if !verifiableExpectation(expectation) {
			return errors.New("stream verification expectation has an invalid data set or byte count")
		}
		if !markDataSet(seen, expectation.DataSetID) {
			return errors.New("stream verification repeats a data set")
		}
		if err := b.verifyCompletedStream(streams, expectation); err != nil {
			return err
		}
	}
	return nil
}

func verifiableExpectation(expectation ServerBackupStreamExpectation) bool {
	return expectation.DataSetID != "" && expectation.SizeBytes >= 0 && expectation.SizeBytes <= expectation.MaximumBytes
}

func (b *FileServerBackupTransferBroker) verifyCompletedStream(streams stepStreams, expectation ServerBackupStreamExpectation) error {
	operation, step := streams.operation, streams.step
	dataPath, metaPath, err := b.streamPaths(operation.OperationID, step.StepID, step.Attempt, expectation.DataSetID)
	if err != nil {
		return err
	}
	record, err := readStagedStreamRecord(metaPath)
	if err != nil {
		return missingEvidence(metaPath, "stream completion evidence is missing")
	}
	if !stagedRecordMatches(record, streams, expectation) ||
		!recordMeasuresExpectation(record, expectation) {
		return errors.New("stream completion evidence does not match the exact operation, step, data set, size, and checksum")
	}
	if streams.storesBytes && !stagedBytesMatch(dataPath, expectation.MaximumBytes, expectation.SizeBytes, expectation.SHA256) {
		return missingEvidence(dataPath, "staged stream bytes do not match the adapter output and trusted expectation")
	}
	return nil
}

// stagedEvidenceGoneError is evidence that was not found in staging, usually
// because it expired or was removed, so it cannot prove its stream.
type stagedEvidenceGoneError struct{ message string }

func (e stagedEvidenceGoneError) Error() string { return e.message }

// missingEvidence reports unusable evidence at path. It is gone only when the
// file does not exist. A file that is damaged or cannot be read may still be
// recovered. The caller has just listed the staging root for its expiry
// sweep, so a root that went missing while the controller runs was already
// reported as its own error. After a restart that is no longer visible: the
// broker creates a missing root when it is built, so evidence on an unmounted
// volume or under an earlier staging path also reads as gone.
func missingEvidence(path, message string) error {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return stagedEvidenceGoneError{message}
	}
	return errors.New(message)
}

// recordMeasuresExpectation reports whether a completed record measured
// exactly the trusted size and checksum.
func recordMeasuresExpectation(record stagedStreamRecord, expectation ServerBackupStreamExpectation) bool {
	return record.Complete && record.ActualSize == expectation.SizeBytes && record.ActualSHA256 == expectation.SHA256
}

// invocationRecordComplete reports whether a running stream finished within
// its maximum and met the size and checksum it was issued with.
func invocationRecordComplete(record stagedStreamRecord, maximumBytes int64) bool {
	return record.Complete && record.ActualSize >= 0 && record.ActualSize <= maximumBytes && recordMeetsOwnExpectation(record)
}

func recordMeetsOwnExpectation(record stagedStreamRecord) bool {
	sizeMet := record.ExpectedSize < 0 || record.ActualSize == record.ExpectedSize
	return sizeMet && recordChecksumMet(record)
}

// recordChecksumMet reports whether a record has no expected checksum or
// measured exactly that checksum.
func recordChecksumMet(record stagedStreamRecord) bool {
	return record.ExpectedSHA256 == "" || record.ActualSHA256 == record.ExpectedSHA256
}

// stagedBytesMatch re-reads a staged file within maximumBytes and reports
// whether it has exactly the given size and SHA-256 digest.
func stagedBytesMatch(path string, maximumBytes, size int64, digest string) bool {
	actualSize, actualDigest, err := hashFileBounded(path, maximumBytes)
	return err == nil && actualSize == size && actualDigest == digest
}
