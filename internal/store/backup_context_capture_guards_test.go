package store

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	bolt "go.etcd.io/bbolt"
)

// Preserve the ineligible-record cases from the former backup context validator
// at the durable capture boundary.
func TestBackupContextCaptureRejectsIneligibleStoredOperations(t *testing.T) {
	for _, tc := range []struct {
		name          string
		operationType string
		status        protocolstate.OperationStatus
	}{
		{"not a backup", "server.stop", protocolstate.OperationPending},
		{"succeeded", "server.backup", protocolstate.OperationSucceeded},
		{"failed", "server.backup", protocolstate.OperationFailed},
		{"cancelled", "server.backup", protocolstate.OperationCancelled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, op := backupContextFixture(t)
			op.Record.OperationType = tc.operationType
			op.Record.RequestSnapshot.OperationType = tc.operationType
			op.Record.Status = tc.status
			setBackupCaptureFixtureOutcome(&op.Record)
			writeBackupCaptureGuardFixture(t, s, op)

			assertBackupCaptureError(t, s, op.Record.OperationID, op.Revision,
				fmt.Errorf("%w: active server.backup required", ErrInvalidRecord))
			assertBackupOperationUnchanged(t, s, op)
		})
	}
}

func setBackupCaptureFixtureOutcome(record *OperationRecord) {
	if protocolstate.IsTerminalOperation(record.Status) {
		completedAt := record.UpdatedAt
		record.CompletedAt = &completedAt
	}
	switch record.Status {
	case protocolstate.OperationSucceeded:
		record.BackupInitialLifecycleState = protocolstate.ServerStopped
		record.Steps[0].Status = protocolstate.StepSkipped
		record.Result = json.RawMessage(`{"partial":false}`)
	case protocolstate.OperationFailed:
		record.Error = json.RawMessage(`{"code":"fixture.failure"}`)
	}
}

func writeBackupCaptureGuardFixture(t *testing.T, s *BoltStore, op StoredOperation) {
	t.Helper()
	payload, err := json.Marshal(operationEnvelope{Record: op.Record, Revision: op.Revision})
	if err != nil {
		t.Fatal(err)
	}
	// Leave the fixture's lock intact so a lock error cannot mask this guard.
	if err := s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(operationsBucket).Put([]byte(op.Record.OperationID), payload)
	}); err != nil {
		t.Fatal(err)
	}
}
