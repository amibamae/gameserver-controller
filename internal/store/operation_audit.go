package store

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

const operationAuditBucketName = "operation_audit_events"

var operationAuditBucket = []byte(operationAuditBucketName)

// OperationAuditAction names the change an audit event records.
type OperationAuditAction string

const (
	// AuditOperationAccepted is the initial audit record of an operation.
	AuditOperationAccepted OperationAuditAction = "operation.accepted"
	// AuditOperationHeld records an operation suspended for an operator.
	AuditOperationHeld OperationAuditAction = "operation.held"
	// AuditOperationResumed records a held operation that continues.
	AuditOperationResumed OperationAuditAction = "operation.resumed"
	// AuditOperationFinished records the final outcome.
	AuditOperationFinished OperationAuditAction = "operation.finished"
)

// OperationAuditEvent is one entry of the operation audit trail. ActorID is
// the authenticated actor whose request was accepted, also on later events.
// Request parameters, secret references, keys and error messages are left
// out; the operation record holds them.
type OperationAuditEvent struct {
	Sequence      uint64                        `json:"sequence"`
	RecordedAt    time.Time                     `json:"recorded_at"`
	Action        OperationAuditAction          `json:"action"`
	ActorID       string                        `json:"actor_id"`
	OperationID   string                        `json:"operation_id"`
	OperationType string                        `json:"operation_type"`
	ServerID      string                        `json:"server_id"`
	EnvironmentID string                        `json:"environment_id"`
	Status        protocolstate.OperationStatus `json:"status"`
	ErrorCode     string                        `json:"error_code,omitempty"`
}

// ListOperationAuditEvents returns up to limit events recorded after the
// given sequence, oldest first. The store has no call that changes or deletes
// an event.
func (s *BoltStore) ListOperationAuditEvents(after uint64, limit int) ([]OperationAuditEvent, error) {
	if limit < 1 {
		return nil, fmt.Errorf("%w: audit event limit must be positive", ErrInvalidRecord)
	}
	var events []OperationAuditEvent
	err := s.db.View(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(operationAuditBucket)
		if bucket == nil {
			return nil
		}
		cursor := bucket.Cursor()
		key, value := cursor.Seek(operationAuditKey(after))
		for ; key != nil && len(events) < limit; key, value = cursor.Next() {
			event, err := decodeOperationAuditEvent(key, value)
			if err != nil {
				return err
			}
			if event.Sequence > after {
				events = append(events, event)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return events, nil
}

func decodeOperationAuditEvent(key, value []byte) (OperationAuditEvent, error) {
	if len(key) != 8 {
		return OperationAuditEvent{}, fmt.Errorf("%w: invalid audit event key", ErrCorruptStore)
	}
	sequence := binary.BigEndian.Uint64(key)
	var event OperationAuditEvent
	if err := json.Unmarshal(value, &event); err != nil || event.Sequence != sequence {
		return OperationAuditEvent{}, fmt.Errorf("%w: decode audit event %d", ErrCorruptStore, sequence)
	}
	return event, nil
}

// operationAuditKey orders events by sequence.
func operationAuditKey(sequence uint64) []byte {
	return binary.BigEndian.AppendUint64(nil, sequence)
}

// auditOperationUpdate records an update that holds, resumes or finishes an
// operation. Ordinary progress is only in the operation record, so a long
// reconciliation cannot grow the audit trail without bound.
func auditOperationUpdate(tx *bolt.Tx, previous protocolstate.OperationStatus, updated OperationRecord) error {
	action := auditedUpdate(previous, updated.Status)
	if action == "" {
		return nil
	}
	return appendOperationAudit(tx, action, updated)
}

// auditedUpdate returns the action of a status change, or "" when the change
// is not audited.
func auditedUpdate(previous, next protocolstate.OperationStatus) OperationAuditAction {
	switch {
	case previous == next:
		return ""
	case protocolstate.IsTerminalOperation(next):
		return AuditOperationFinished
	case next == protocolstate.OperationNeedsOperator:
		return AuditOperationHeld
	case previous == protocolstate.OperationNeedsOperator:
		return AuditOperationResumed
	}
	return ""
}

// appendOperationAudit adds the next event in the caller's transaction, so
// the change it describes and the event commit together or not at all.
func appendOperationAudit(tx *bolt.Tx, action OperationAuditAction, record OperationRecord) error {
	bucket, err := tx.CreateBucketIfNotExists(operationAuditBucket)
	if err != nil {
		return fmt.Errorf("open audit trail: %w", err)
	}
	sequence, err := bucket.NextSequence()
	if err != nil {
		return fmt.Errorf("number audit event: %w", err)
	}
	key := operationAuditKey(sequence)
	if bucket.Get(key) != nil {
		return fmt.Errorf("%w: audit event %d already exists", ErrCorruptStore, sequence)
	}
	encoded, err := json.Marshal(OperationAuditEvent{
		Sequence: sequence, RecordedAt: record.UpdatedAt, Action: action, ActorID: record.ActorID,
		OperationID: record.OperationID, OperationType: record.OperationType,
		ServerID: record.Target.ServerID, EnvironmentID: record.Target.EnvironmentID,
		Status: record.Status, ErrorCode: auditedErrorCode(record.Error),
	})
	if err != nil {
		return fmt.Errorf("encode audit event: %w", err)
	}
	return bucket.Put(key, encoded)
}

// auditedErrorCode returns only the code of a structured error, and only when
// it is a plain dotted name, so free text cannot reach the audit trail. An
// error without such a code is recorded without one: the operation record
// keeps the error itself, and refusing the update would strand the operation.
func auditedErrorCode(document json.RawMessage) string {
	var structured struct {
		Code string `json:"code"`
	}
	if len(document) == 0 || json.Unmarshal(document, &structured) != nil {
		return ""
	}
	if !validLowerName(structured.Code, 160, "._-") {
		return ""
	}
	return structured.Code
}
