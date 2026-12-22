package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	bolt "go.etcd.io/bbolt"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

const (
	operatorResumesBucketName = "operator_resumes"
	maxResumeEvidence         = 1000
	// maxResumeExecutionID is the protocol's external_id limit.
	maxResumeExecutionID = 1024
)

var operatorResumesBucket = []byte(operatorResumesBucketName)

var (
	ErrOperatorResumeNotFound = errors.New("no operator resume is recorded for this operation")
	ErrOperatorResumeInvalid  = errors.New("invalid operator resume record")
	ErrOperatorResumeExists   = errors.New("a different operator resume is already recorded for this exact hold")
	ErrOperationHoldChanged   = errors.New("the operation is no longer held exactly as the operator saw it")
)

// OperatorResumeRecord is an operator's decision to send one held operation
// back to reconciliation. HeldAt is the operation's UpdatedAt at that hold.
// Every operation update changes it, so a record applies to one hold only.
// ExecutionID names the external execution the operator found for the held
// step; the controller must still confirm it with a read-only inspection.
// Records are never changed or deleted.
type OperatorResumeRecord struct {
	OperationID   string    `json:"operation_id"`
	OperationType string    `json:"operation_type"`
	ServerID      string    `json:"server_id"`
	EnvironmentID string    `json:"environment_id"`
	StepID        string    `json:"step_id"`
	StepAttempt   int       `json:"step_attempt"`
	HoldCode      string    `json:"hold_code"`
	HeldAt        time.Time `json:"held_at"`
	Operator      string    `json:"operator"`
	Evidence      string    `json:"evidence"`
	ExecutionID   string    `json:"execution_id,omitempty"`
	RecordedAt    time.Time `json:"recorded_at"`
}

// RecordOperatorResume stores a decision for the operation's current hold. It
// does not change the operation. The operation must still be held as the
// record says and must own its server lock. Repeating the same decision
// returns the stored record; a different one for the same hold is refused.
func (s *BoltStore) RecordOperatorResume(record OperatorResumeRecord) (OperatorResumeRecord, error) {
	if !operatorResumeValid(record) {
		return OperatorResumeRecord{}, ErrOperatorResumeInvalid
	}
	stored := record
	err := s.db.Update(func(tx *bolt.Tx) error {
		if err := requireHeldOperationTx(tx, record); err != nil {
			return err
		}
		bucket, err := tx.CreateBucketIfNotExists(operatorResumesBucket)
		if err != nil {
			return err
		}
		stored, err = putOperatorResume(bucket, record)
		return err
	})
	if err != nil {
		return OperatorResumeRecord{}, err
	}
	return stored, nil
}

// ListOperatorResumes returns the operation's recorded decisions, oldest hold
// first.
func (s *BoltStore) ListOperatorResumes(operationID string) ([]OperatorResumeRecord, error) {
	records := []OperatorResumeRecord{}
	err := s.db.View(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(operatorResumesBucket)
		if bucket == nil {
			return nil
		}
		prefix := operatorResumePrefix(operationID)
		cursor := bucket.Cursor()
		for key, value := cursor.Seek(prefix); bytes.HasPrefix(key, prefix); key, value = cursor.Next() {
			record, err := decodeOperatorResume(key, value)
			if err != nil {
				return err
			}
			records = append(records, record)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return records, nil
}

// LatestOperatorResume returns the decision for the operation's most recent
// decided hold, or ErrOperatorResumeNotFound.
func (s *BoltStore) LatestOperatorResume(operationID string) (OperatorResumeRecord, error) {
	records, err := s.ListOperatorResumes(operationID)
	if err != nil {
		return OperatorResumeRecord{}, err
	}
	if len(records) == 0 {
		return OperatorResumeRecord{}, ErrOperatorResumeNotFound
	}
	return records[len(records)-1], nil
}

// requireHeldOperationTx requires the operation to be in needs_operator since
// record.HeldAt, for the same target, and to own its durable server lock.
func requireHeldOperationTx(tx *bolt.Tx, record OperatorResumeRecord) error {
	value := tx.Bucket(operationsBucket).Get([]byte(record.OperationID))
	if value == nil {
		return ErrNotFound
	}
	current, err := decodeEnvelope(value)
	if err != nil {
		return err
	}
	if !heldAsRecorded(current.Record, record) {
		return ErrOperationHoldChanged
	}
	scope, required := requiredLogicalServerLock(current.Record)
	if !required {
		return nil
	}
	return requireOperationLock(tx, record.OperationID, scope)
}

func heldAsRecorded(operation OperationRecord, record OperatorResumeRecord) bool {
	sameTarget := operation.OperationType == record.OperationType &&
		operation.Target.ServerID == record.ServerID && operation.Target.EnvironmentID == record.EnvironmentID
	return sameTarget && operation.Status == protocolstate.OperationNeedsOperator && operation.UpdatedAt.Equal(record.HeldAt)
}

func putOperatorResume(bucket *bolt.Bucket, record OperatorResumeRecord) (OperatorResumeRecord, error) {
	key := operatorResumeKey(record)
	if value := bucket.Get(key); value != nil {
		existing, err := decodeOperatorResume(key, value)
		if err != nil {
			return OperatorResumeRecord{}, err
		}
		if !sameOperatorResume(existing, record) {
			return OperatorResumeRecord{}, ErrOperatorResumeExists
		}
		return existing, nil
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		return OperatorResumeRecord{}, fmt.Errorf("encode operator resume: %w", err)
	}
	return record, bucket.Put(key, encoded)
}

// sameOperatorResume ignores when each decision was recorded.
func sameOperatorResume(left, right OperatorResumeRecord) bool {
	if !left.HeldAt.Equal(right.HeldAt) {
		return false
	}
	left.HeldAt, right.HeldAt = time.Time{}, time.Time{}
	left.RecordedAt, right.RecordedAt = time.Time{}, time.Time{}
	return left == right
}

func decodeOperatorResume(key, value []byte) (OperatorResumeRecord, error) {
	var record OperatorResumeRecord
	if err := json.Unmarshal(value, &record); err != nil || !bytes.Equal(key, operatorResumeKey(record)) {
		return OperatorResumeRecord{}, fmt.Errorf("%w: decode operator resume", ErrCorruptStore)
	}
	return record, nil
}

func operatorResumePrefix(operationID string) []byte {
	return append([]byte(operationID), 0)
}

// operatorResumeKey orders one operation's decisions by hold. The fixed width
// keeps byte order equal to time order.
func operatorResumeKey(record OperatorResumeRecord) []byte {
	return fmt.Appendf(operatorResumePrefix(record.OperationID), "%020d", record.HeldAt.UnixNano())
}

func operatorResumeValid(record OperatorResumeRecord) bool {
	return operatorResumeTargetValid(record) && operatorResumeHoldValid(record) && operatorResumeDecisionValid(record)
}

func operatorResumeTargetValid(record OperatorResumeRecord) bool {
	return boundedText(record.OperationID) && !strings.ContainsRune(record.OperationID, 0) &&
		boundedText(record.OperationType) && operatorResumeServerNamed(record)
}

func operatorResumeServerNamed(record OperatorResumeRecord) bool {
	return boundedText(record.ServerID) && boundedText(record.EnvironmentID)
}

func operatorResumeHoldValid(record OperatorResumeRecord) bool {
	return boundedText(record.StepID) && record.StepAttempt >= 0 && boundedText(record.HoldCode) && !record.HeldAt.IsZero()
}

func operatorResumeDecisionValid(record OperatorResumeRecord) bool {
	executionValid := record.ExecutionID == "" || plainText(record.ExecutionID, maxResumeExecutionID)
	return plainText(record.Operator, 200) && plainText(record.Evidence, maxResumeEvidence) &&
		executionValid && !record.RecordedAt.IsZero()
}

// plainText requires non-blank UTF-8 text of at most limit bytes on one line,
// without control or invisible formatting characters, so a record prints as
// the operator typed it.
func plainText(value string, limit int) bool {
	return strings.TrimSpace(value) != "" && len(value) <= limit && utf8.ValidString(value) &&
		!strings.ContainsFunc(value, hiddenRune)
}

// hiddenRune reports control, formatting (such as text direction) and line
// separator characters.
func hiddenRune(r rune) bool { return unicode.In(r, unicode.C, unicode.Zl, unicode.Zp) }
