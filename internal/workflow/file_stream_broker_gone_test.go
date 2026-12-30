package workflow

import (
	"context"
	"errors"
	"os"
	"runtime"
	"testing"
)

// readbackEvidence is a completed readback whose record and bytes are staged.
type readbackEvidence struct {
	brokerR3Completed
	broker             *FileServerBackupTransferBroker
	dataPath, metaPath string
}

func newReadbackEvidence(t *testing.T) *readbackEvidence {
	t.Helper()
	r := &readbackEvidence{brokerR3Completed: brokerR3CompletedReadback(t), broker: brokerR3New(t, 16)}
	r.dataPath, r.metaPath = brokerR3Paths(t, r.broker, r.operation.OperationID, r.step, "world")
	brokerR3Write(t, r.dataPath, []byte("data"))
	brokerR3WriteRecord(t, r.metaPath, brokerR3CompleteRecord(r.broker, r.operation, r.step, r.expectations[0], true))
	return r
}

func removeStaged(t *testing.T, path string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
}

// TestBrokerReportsOnlyAbsentEvidenceAsGone pins which failures say that the
// evidence can never come back: it expired, or its file does not exist.
func TestBrokerReportsOnlyAbsentEvidenceAsGone(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		gone       bool
		change     func(*testing.T, *readbackEvidence)
	}{
		{"expired", brokerR3ErrNoEvidence, true, func(t *testing.T, r *readbackEvidence) {
			brokerR3Backdate(t, r.broker.operationDirectory(r.operation.OperationID), 2*r.broker.artifactLifetime)
		}},
		{"record absent", brokerR3ErrNoEvidence, true, func(t *testing.T, r *readbackEvidence) { removeStaged(t, r.metaPath) }},
		{"bytes absent", brokerR3ErrStagedBytes, true, func(t *testing.T, r *readbackEvidence) { removeStaged(t, r.dataPath) }},
		{"record damaged", brokerR3ErrNoEvidence, false, func(t *testing.T, r *readbackEvidence) { brokerR3Write(t, r.metaPath, []byte("{")) }},
		{"record not a file", brokerR3ErrNoEvidence, false, func(t *testing.T, r *readbackEvidence) {
			removeStaged(t, r.metaPath)
			if err := os.Mkdir(r.metaPath, 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{"record of another attempt", brokerR3ErrEvidence, false, func(t *testing.T, r *readbackEvidence) {
			record := brokerR3ReadRecord(t, r.metaPath)
			record.Attempt++
			brokerR3WriteRecord(t, r.metaPath, record)
		}},
		{"bytes changed", brokerR3ErrStagedBytes, false, func(t *testing.T, r *readbackEvidence) { brokerR3Write(t, r.dataPath, []byte("DATA")) }},
		{"run ended", brokerR3ErrCompleted, false, func(t *testing.T, r *readbackEvidence) {
			ended, cancel := context.WithCancel(r.ctx)
			cancel()
			r.ctx = ended
			removeStaged(t, r.metaPath)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newReadbackEvidence(t)
			brokerR3WantResult(t, r.verify(r.broker), "")
			tc.change(t, r)
			err := r.verify(r.broker)
			brokerR3WantErr(t, err, tc.want)
			var gone stagedEvidenceGoneError
			if errors.As(err, &gone) != tc.gone {
				t.Errorf("%v reported as gone = %t, want %t", err, !tc.gone, tc.gone)
			}
		})
	}
}

// TestBrokerDoesNotReportAnUnreachableStagingRootAsGone pins that evidence in
// a staging directory that cannot be listed is not proven gone.
func TestBrokerDoesNotReportAnUnreachableStagingRootAsGone(t *testing.T) {
	r := newReadbackEvidence(t)
	removeStaged(t, r.broker.root)
	err := r.verify(r.broker)
	var gone stagedEvidenceGoneError
	if !errors.Is(err, os.ErrNotExist) || errors.As(err, &gone) {
		t.Fatalf("verify without a staging root = %v, want its own read error", err)
	}
}

// restartedBroker is a new broker on the same staging root, which it creates
// when it is missing.
func restartedBroker(t *testing.T, stopped *FileServerBackupTransferBroker) *FileServerBackupTransferBroker {
	t.Helper()
	if runtime.GOOS == "windows" {
		// As in brokerR3New, the constructor needs a private POSIX directory.
		if err := os.MkdirAll(stopped.root, 0o700); err != nil {
			t.Fatal(err)
		}
		return &FileServerBackupTransferBroker{root: stopped.root, maxStagingBytes: stopped.maxStagingBytes,
			transferLifetime: stopped.transferLifetime, artifactLifetime: stopped.artifactLifetime}
	}
	broker, err := NewFileServerBackupTransferBroker(stopped.root, stopped.maxStagingBytes, stopped.transferLifetime, stopped.artifactLifetime)
	if err != nil {
		t.Fatal(err)
	}
	return broker
}

// TestBrokerReportsEvidenceUnderARecreatedRootAsGone pins the limit after a
// restart: the constructor creates a missing staging root, so evidence that
// was on an unmounted volume or under another path is also not found.
func TestBrokerReportsEvidenceUnderARecreatedRootAsGone(t *testing.T) {
	r := newReadbackEvidence(t)
	removeStaged(t, r.broker.root)
	err := r.verify(restartedBroker(t, r.broker))
	brokerR3WantErr(t, err, brokerR3ErrNoEvidence)
	var gone stagedEvidenceGoneError
	if !errors.As(err, &gone) {
		t.Errorf("%v is not reported as gone", err)
	}
}

// TestMissingEvidenceNeedsProofOfAbsence pins that a path that cannot be
// examined at all is not reported as gone.
func TestMissingEvidenceNeedsProofOfAbsence(t *testing.T) {
	err := missingEvidence("staged\x00record", brokerR3ErrNoEvidence)
	brokerR3WantErr(t, err, brokerR3ErrNoEvidence)
	var gone stagedEvidenceGoneError
	if errors.As(err, &gone) {
		t.Fatal("evidence at a path that cannot be examined is reported as gone")
	}
}
