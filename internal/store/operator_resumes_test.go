package store

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

// heldTestOperation accepts an operation with its server lock and suspends it
// with an unknown step outcome.
func heldTestOperation(t *testing.T, database *BoltStore) StoredOperation {
	t.Helper()
	testLogicalServerFixture(t, database)
	record, scope := serverBackupRecord("held-operation")
	record.OperationType, record.RequestSnapshot.OperationType = "server.start", "server.start"
	current, _, err := database.AcceptOperation(record, proofOf("v1", verifier("v1", 1, 2)), []string{scope})
	if err != nil {
		t.Fatal(err)
	}
	current = updateTestOperation(t, database, current, protocolstate.OperationRunning, protocolstate.StepRunning)
	return holdTestOperation(t, database, current)
}

func holdTestOperation(t *testing.T, database *BoltStore, current StoredOperation) StoredOperation {
	t.Helper()
	if current.Record.Status == protocolstate.OperationRunning {
		current = updateTestOperation(t, database, current, protocolstate.OperationReconciling, protocolstate.StepOutcomeUnknown)
	}
	return updateTestOperation(t, database, current, protocolstate.OperationNeedsOperator, protocolstate.StepOutcomeUnknown)
}

func updateTestOperation(t *testing.T, database *BoltStore, current StoredOperation, status protocolstate.OperationStatus, step protocolstate.StepStatus) StoredOperation {
	t.Helper()
	next := current.Record
	next.Steps = append([]OperationStep(nil), next.Steps...)
	next.Status, next.Steps[0].Status, next.Steps[0].Attempt = status, step, 1
	next.Error = nil
	if status == protocolstate.OperationNeedsOperator {
		next.Error = json.RawMessage(`{"code":"core.reconciliation.operator_required"}`)
	}
	updated, err := database.UpdateOperation(current.Revision, next)
	if err != nil {
		t.Fatal(err)
	}
	return updated
}

func testOperatorResume(held StoredOperation) OperatorResumeRecord {
	return OperatorResumeRecord{OperationID: held.Record.OperationID, OperationType: held.Record.OperationType,
		ServerID: held.Record.Target.ServerID, EnvironmentID: held.Record.Target.EnvironmentID, StepID: "validate", StepAttempt: 1,
		HoldCode: "core.reconciliation.operator_required", HeldAt: held.Record.UpdatedAt, Operator: "alex (uid 0)",
		Evidence: "checked the provider console", ExecutionID: "execution-1", RecordedAt: approvalTestTime}
}

func TestOperatorResumeRejectsInvalidRecords(t *testing.T) {
	database := openTestStore(t)
	valid := testOperatorResume(heldTestOperation(t, database))
	for name, mutate := range map[string]func(*OperatorResumeRecord){
		"no operation":          func(r *OperatorResumeRecord) { r.OperationID = "" },
		"separator in ID":       func(r *OperatorResumeRecord) { r.OperationID = "a\x00b" },
		"no operation type":     func(r *OperatorResumeRecord) { r.OperationType = " " },
		"no server":             func(r *OperatorResumeRecord) { r.ServerID = "" },
		"no environment":        func(r *OperatorResumeRecord) { r.EnvironmentID = "" },
		"no step":               func(r *OperatorResumeRecord) { r.StepID = "" },
		"negative attempt":      func(r *OperatorResumeRecord) { r.StepAttempt = -1 },
		"no hold code":          func(r *OperatorResumeRecord) { r.HoldCode = "" },
		"no hold time":          func(r *OperatorResumeRecord) { r.HeldAt = time.Time{} },
		"no operator":           func(r *OperatorResumeRecord) { r.Operator = " " },
		"long operator":         func(r *OperatorResumeRecord) { r.Operator = strings.Repeat("o", 201) },
		"no evidence":           func(r *OperatorResumeRecord) { r.Evidence = "" },
		"long evidence":         func(r *OperatorResumeRecord) { r.Evidence = strings.Repeat("e", 1001) },
		"evidence with newline": func(r *OperatorResumeRecord) { r.Evidence = "line\nline" },
		"reversed text":         func(r *OperatorResumeRecord) { r.Evidence = "vm-1\u202e2-mv" },
		"hidden space":          func(r *OperatorResumeRecord) { r.Operator = "al\u200bex" },
		"line separator":        func(r *OperatorResumeRecord) { r.ExecutionID = "execution\u20281" },
		"invalid text":          func(r *OperatorResumeRecord) { r.Evidence = "\xff" },
		"blank execution":       func(r *OperatorResumeRecord) { r.ExecutionID = " " },
		"long execution":        func(r *OperatorResumeRecord) { r.ExecutionID = strings.Repeat("x", 1025) },
		"no record time":        func(r *OperatorResumeRecord) { r.RecordedAt = time.Time{} },
	} {
		t.Run(name, func(t *testing.T) {
			record := valid
			mutate(&record)
			if _, err := database.RecordOperatorResume(record); err == nil || err.Error() != "invalid operator resume record" {
				t.Fatalf("RecordOperatorResume = %v, want %v", err, ErrOperatorResumeInvalid)
			}
		})
	}
	if _, err := database.LatestOperatorResume(valid.OperationID); !errors.Is(err, ErrOperatorResumeNotFound) {
		t.Fatalf("an invalid record was stored: %v", err)
	}
}

func mustRecordResume(t *testing.T, database *BoltStore, record OperatorResumeRecord) OperatorResumeRecord {
	t.Helper()
	stored, err := database.RecordOperatorResume(record)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

func refuseResume(t *testing.T, database *BoltStore, record OperatorResumeRecord, want string) {
	t.Helper()
	if _, err := database.RecordOperatorResume(record); err == nil || err.Error() != want {
		t.Fatalf("RecordOperatorResume = %v, want %q", err, want)
	}
}

// TestOperatorResumeIsRecordedOnce repeats and changes a decision after the
// store was reopened. The first one stays and the operation is untouched.
func TestOperatorResumeIsRecordedOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "controller.db")
	database, err := OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	held := heldTestOperation(t, database)
	first := testOperatorResume(held)
	if stored := mustRecordResume(t, database, first); stored != first {
		t.Fatalf("first decision = %+v, want %+v", stored, first)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	database = reopenAfterCrash(t, path)
	repeated := first
	repeated.RecordedAt = first.RecordedAt.Add(time.Hour)
	if stored := mustRecordResume(t, database, repeated); !stored.RecordedAt.Equal(first.RecordedAt) {
		t.Fatalf("repeated decision = %+v, want the stored one", stored)
	}
	changed := first
	changed.ExecutionID = "execution-2"
	refuseResume(t, database, changed, "a different operator resume is already recorded for this exact hold")
	if unchanged, err := database.GetOperation(held.Record.OperationID); err != nil || unchanged.Revision != held.Revision {
		t.Fatalf("recording a decision changed the operation: revision %d, %v", unchanged.Revision, err)
	}
}

// TestOperatorResumeBelongsToOneHold resumes the operation and holds it
// again. Only the newer hold accepts a decision.
func TestOperatorResumeBelongsToOneHold(t *testing.T) {
	database := openTestStore(t)
	held := heldTestOperation(t, database)
	first := mustRecordResume(t, database, testOperatorResume(held))
	const changed = "the operation is no longer held exactly as the operator saw it"

	resumed := updateTestOperation(t, database, held, protocolstate.OperationReconciling, protocolstate.StepOutcomeUnknown)
	refuseResume(t, database, first, changed)
	again := holdTestOperation(t, database, resumed)
	refuseResume(t, database, first, changed)
	second := mustRecordResume(t, database, testOperatorResume(again))
	records, err := database.ListOperatorResumes(first.OperationID)
	if err != nil || len(records) != 2 || !records[0].HeldAt.Equal(first.HeldAt) {
		t.Fatalf("decisions = %+v, %v; want both, oldest first", records, err)
	}
	if latest, err := database.LatestOperatorResume(first.OperationID); err != nil || !latest.HeldAt.Equal(second.HeldAt) {
		t.Fatalf("latest decision = %+v, %v; want the second", latest, err)
	}
}

func TestOperatorResumeNeedsTheExactLockedOperation(t *testing.T) {
	database := openTestStore(t)
	valid := testOperatorResume(heldTestOperation(t, database))
	unknown := valid
	unknown.OperationID = "held"
	if _, err := database.RecordOperatorResume(unknown); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown operation = %v, want %v", err, ErrNotFound)
	}
	for name, mutate := range map[string]func(*OperatorResumeRecord){
		"type":        func(r *OperatorResumeRecord) { r.OperationType = "server.provision" },
		"server":      func(r *OperatorResumeRecord) { r.ServerID = "server-2" },
		"environment": func(r *OperatorResumeRecord) { r.EnvironmentID = "production" },
	} {
		record := valid
		mutate(&record)
		if _, err := database.RecordOperatorResume(record); !errors.Is(err, ErrOperationHoldChanged) {
			t.Fatalf("another %s = %v, want %v", name, err, ErrOperationHoldChanged)
		}
	}
	if err := database.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(operationLocksBucket).Delete([]byte(valid.OperationID))
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.RecordOperatorResume(valid); !errors.Is(err, ErrCorruptStore) {
		t.Fatalf("decision without the server lock = %v, want %v", err, ErrCorruptStore)
	}
}

// TestOperatorResumeKeepsOperationsApart stores decisions for an operation
// whose ID starts with another operation's ID.
func TestOperatorResumeKeepsOperationsApart(t *testing.T) {
	database := openTestStore(t)
	longer := testOperatorResume(heldTestOperation(t, database))
	if _, err := database.RecordOperatorResume(longer); err != nil {
		t.Fatal(err)
	}
	shorter := strings.TrimSuffix(longer.OperationID, "-operation")
	if records, err := database.ListOperatorResumes(shorter); err != nil || len(records) != 0 {
		t.Fatalf("decisions of %q = %+v, %v; want none of %q", shorter, records, err, longer.OperationID)
	}
}

func TestOperatorResumeDetectsCorruptRecords(t *testing.T) {
	database := openTestStore(t)
	record := testOperatorResume(heldTestOperation(t, database))
	if _, err := database.RecordOperatorResume(record); err != nil {
		t.Fatal(err)
	}
	if err := database.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(operatorResumesBucket).Put(operatorResumeKey(record), []byte(`{"operation_id":"other"}`))
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.LatestOperatorResume(record.OperationID); !errors.Is(err, ErrCorruptStore) {
		t.Fatalf("LatestOperatorResume = %v, want %v", err, ErrCorruptStore)
	}
	if _, err := database.RecordOperatorResume(record); !errors.Is(err, ErrCorruptStore) {
		t.Fatalf("RecordOperatorResume over a corrupt record = %v, want %v", err, ErrCorruptStore)
	}
}
