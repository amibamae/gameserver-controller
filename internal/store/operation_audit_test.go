package store

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

// acceptAudited accepts one server.backup and returns it with its lock scope.
func acceptAudited(t *testing.T, store *BoltStore, id string, digest byte) StoredOperation {
	t.Helper()
	record, scope := serverBackupRecord(id)
	record.RequestSnapshot.Parameters = json.RawMessage(`{"note":"parameter-canary"}`)
	accepted, _, err := store.AcceptOperation(record, proofOf("v1", verifier("v1", digest, 2)), []string{scope})
	if err != nil {
		t.Fatal(err)
	}
	return accepted
}

func auditEvents(t *testing.T, store *BoltStore) []OperationAuditEvent {
	t.Helper()
	events, err := store.ListOperationAuditEvents(0, 100)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

// moveAudited applies the statuses in order. A failure gets an error whose
// message must not reach the audit trail.
func moveAudited(t *testing.T, store *BoltStore, stored StoredOperation, statuses ...protocolstate.OperationStatus) StoredOperation {
	t.Helper()
	for _, status := range statuses {
		stored = storeR3Update(t, store, stored, func(record *OperationRecord) {
			record.Status = status
			record.Error = nil
			if status == protocolstate.OperationFailed {
				record.Error = json.RawMessage(`{"code":"core.test.failed","message":"message-canary"}`)
			}
		})
	}
	return stored
}

func TestAcceptedOperationHasOneInitialAuditEvent(t *testing.T) {
	store := openTestStore(t)
	testLogicalServerFixture(t, store)
	before := len(auditEvents(t, store))
	accepted := acceptAudited(t, store, "audited", 1)

	events := auditEvents(t, store)[before:]
	record := accepted.Record
	want := []OperationAuditEvent{{Sequence: uint64(before + 1), RecordedAt: record.CreatedAt, Action: AuditOperationAccepted,
		ActorID: record.ActorID, OperationID: "audited", OperationType: "server.backup",
		ServerID: record.Target.ServerID, EnvironmentID: record.Target.EnvironmentID, Status: protocolstate.OperationPending}}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("audit events = %+v, want %+v", events, want)
	}

	// A replay returns the same operation and is not a second acceptance.
	acceptAudited(t, store, "replayed", 1)
	// A refused request never became an operation.
	refused, scope := serverBackupRecord("refused")
	_, _, err := store.AcceptOperation(refused, proofOf("v1", verifier("v1", 9, 9)), []string{scope})
	if !errors.Is(err, ErrResourceConflict) {
		t.Fatalf("second operation on a locked server = %v, want %v", err, ErrResourceConflict)
	}
	if got := len(auditEvents(t, store)) - before; got != 1 {
		t.Fatalf("audit events after a replay and a refusal = %d, want 1", got)
	}
}

func TestOperationAuditRecordsHoldsAndOutcomes(t *testing.T) {
	const (
		running     = protocolstate.OperationRunning
		waiting     = protocolstate.OperationWaiting
		reconciling = protocolstate.OperationReconciling
		held        = protocolstate.OperationNeedsOperator
		failed      = protocolstate.OperationFailed
		cancelled   = protocolstate.OperationCancelled
	)
	for _, test := range []struct {
		name     string
		statuses []protocolstate.OperationStatus
		want     []string
	}{
		{"ordinary progress is not audited", []protocolstate.OperationStatus{running, waiting, reconciling, running}, nil},
		{"failure", []protocolstate.OperationStatus{running, failed}, []string{"operation.finished failed core.test.failed"}},
		{"hold and resume", []protocolstate.OperationStatus{running, held, running}, []string{"operation.held needs_operator ", "operation.resumed running "}},
		{"hold and resume while reconciling", []protocolstate.OperationStatus{running, reconciling, held, reconciling}, []string{"operation.held needs_operator ", "operation.resumed reconciling "}},
		{"hold while waiting", []protocolstate.OperationStatus{running, waiting, held}, []string{"operation.held needs_operator "}},
		{"cancelled", []protocolstate.OperationStatus{running, reconciling, cancelled}, []string{"operation.finished cancelled "}},
		{"held then failed", []protocolstate.OperationStatus{running, held, failed}, []string{"operation.held needs_operator ", "operation.finished failed core.test.failed"}},
		{"update of a held operation", []protocolstate.OperationStatus{running, held, held}, []string{"operation.held needs_operator "}},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := openTestStore(t)
			testLogicalServerFixture(t, store)
			accepted := acceptAudited(t, store, "audited", 1)
			before := auditEvents(t, store)
			moveAudited(t, store, accepted, test.statuses...)

			var got []string
			for _, event := range auditEvents(t, store)[len(before):] {
				got = append(got, string(event.Action)+" "+string(event.Status)+" "+event.ErrorCode)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("audit events = %q, want %q", got, test.want)
			}
		})
	}
}

// TestOperationAuditUsesTheOperationsTime uses an old update time, so reading
// the clock instead cannot give the same value.
func TestOperationAuditUsesTheOperationsTime(t *testing.T) {
	store := openTestStore(t)
	record := testOperation("audited")
	record.UpdatedAt = time.Date(2001, 2, 3, 4, 5, 6, 7, time.UTC)
	if err := store.db.Update(func(tx *bolt.Tx) error {
		return appendOperationAudit(tx, AuditOperationFinished, record)
	}); err != nil {
		t.Fatal(err)
	}
	if events := auditEvents(t, store); len(events) != 1 || !events[0].RecordedAt.Equal(record.UpdatedAt) {
		t.Fatalf("audit events = %+v, want one recorded at %s", events, record.UpdatedAt)
	}
}

// TestOperationAuditFailureRefusesTheChange rewinds the sequence so the next
// event would replace an existing one. The change it describes must not
// commit without its audit event.
func TestOperationAuditFailureRefusesTheChange(t *testing.T) {
	store := openTestStore(t)
	testLogicalServerFixture(t, store)
	accepted := moveAudited(t, store, acceptAudited(t, store, "audited", 1), protocolstate.OperationRunning)
	events := auditEvents(t, store)
	last := events[len(events)-1].Sequence
	if err := store.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(operationAuditBucket).SetSequence(last - 1)
	}); err != nil {
		t.Fatal(err)
	}

	failed := accepted.Record
	failed.Status = protocolstate.OperationFailed
	failed.Error = json.RawMessage(`{"code":"core.test.failed"}`)
	_, err := store.UpdateOperation(accepted.Revision, failed)
	requireAuditOverwriteRefused(t, err)
	if stored, err := store.GetOperation("audited"); err != nil || !reflect.DeepEqual(stored, accepted) {
		t.Fatalf("operation after a refused audit write = %+v, %v, want it unchanged", stored, err)
	}

	other := testOperation("unaudited")
	other.RequestFingerprint = "sha256:" + strings.Repeat("e", 64)
	_, _, err = store.AcceptOperation(other, proofOf("v1", verifier("v1", 7, 8)), []string{"other-scope"})
	requireAuditOverwriteRefused(t, err)
	if _, err := store.GetOperation("unaudited"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("operation without an audit event = %v, want %v", err, ErrNotFound)
	}
	if got := auditEvents(t, store); !reflect.DeepEqual(got, events) {
		t.Fatalf("audit events = %+v, want them unchanged %+v", got, events)
	}
}

func requireAuditOverwriteRefused(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, ErrCorruptStore) || !strings.HasSuffix(err.Error(), "already exists") {
		t.Fatalf("error = %v, want %v for an existing audit event", err, ErrCorruptStore)
	}
}

func TestOperationAuditKeepsRequestDetailsOut(t *testing.T) {
	store := openTestStore(t)
	testLogicalServerFixture(t, store)
	moveAudited(t, store, acceptAudited(t, store, "audited", 1), protocolstate.OperationRunning, protocolstate.OperationFailed)
	raw := ""
	for _, value := range storeR3Snapshot(t, store.db)[operationAuditBucketName] {
		raw += value
	}
	if !strings.Contains(raw, "core.test.failed") {
		t.Fatalf("audit bucket %q has no outcome to check", raw)
	}
	record, _ := serverBackupRecord("audited")
	for _, private := range []string{"parameter-canary", "message-canary", record.IdempotencyKey, record.RequestFingerprint} {
		if strings.Contains(raw, private) {
			t.Fatalf("audit bucket %q contains %q", raw, private)
		}
	}
}

func TestOperationAuditSurvivesReopenAndPages(t *testing.T) {
	path := filepath.Join(t.TempDir(), "operations.db")
	store, err := OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	testLogicalServerFixture(t, store)
	moveAudited(t, store, acceptAudited(t, store, "audited", 1), protocolstate.OperationRunning, protocolstate.OperationFailed)
	want := auditEvents(t, store)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenBoltReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got := auditEvents(t, reopened); len(got) < 2 || !reflect.DeepEqual(got, want) {
		t.Fatalf("audit events after reopen = %+v, want %+v", got, want)
	}
	for start, after := range []uint64{0, want[0].Sequence} {
		page, err := reopened.ListOperationAuditEvents(after, 1)
		if err != nil || !reflect.DeepEqual(page, want[start:start+1]) {
			t.Fatalf("page after %d = %+v, %v, want %+v", after, page, err, want[start:start+1])
		}
	}
	if _, err := reopened.ListOperationAuditEvents(0, 0); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("page of no events = %v, want %v", err, ErrInvalidRecord)
	}
}

func TestListOperationAuditEventsOfAnOlderStore(t *testing.T) {
	if events := auditEvents(t, openTestStore(t)); len(events) != 0 {
		t.Fatalf("audit events of a store without any = %+v", events)
	}
}

func TestListOperationAuditEventsReportsCorruption(t *testing.T) {
	for _, test := range []struct{ name, key, value, message string }{
		{"not JSON", string(operationAuditKey(1)), "{", "decode audit event 1"},
		{"another sequence", string(operationAuditKey(1)), `{"sequence":2}`, "decode audit event 1"},
		{"short key", "\x01", `{"sequence":1}`, "invalid audit event key"},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := openTestStore(t)
			if err := store.db.Update(func(tx *bolt.Tx) error {
				bucket, err := tx.CreateBucketIfNotExists(operationAuditBucket)
				if err != nil {
					return err
				}
				return bucket.Put([]byte(test.key), []byte(test.value))
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := store.ListOperationAuditEvents(0, 10); !errors.Is(err, ErrCorruptStore) || !strings.HasSuffix(err.Error(), test.message) {
				t.Fatalf("corrupt audit event = %v, want %q", err, test.message)
			}
		})
	}
}

func TestAuditedErrorCodeWithoutAReadableCode(t *testing.T) {
	for _, document := range []string{"", `{"message":"no code"}`, `{"code":7}`, `{"code":"free text canary"}`} {
		if code := auditedErrorCode(json.RawMessage(document)); code != "" {
			t.Fatalf("code of %q = %q, want none", document, code)
		}
	}
}
