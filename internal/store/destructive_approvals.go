package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

const destructiveApprovalsBucketName = "destructive_approvals"

var destructiveApprovalsBucket = []byte(destructiveApprovalsBucketName)

var (
	ErrApprovalNotFound     = errors.New("destructive approval not found")
	ErrApprovalExists       = errors.New("destructive approval already exists")
	ErrApprovalInvalid      = errors.New("invalid destructive approval record")
	ErrApprovalRevoked      = errors.New("destructive approval revoked")
	ErrApprovalExpired      = errors.New("destructive approval expired")
	ErrApprovalBoundToOther = errors.New("destructive approval is bound to another operation")
	approvalIDPattern       = regexp.MustCompile(`^[a-f0-9]{32}$`)
	approvalFingerprint     = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

// DestructiveApprovalRecord is an operator's approval for one exact
// destructive plan. PlanFingerprint covers the action, logical server,
// environment, instance, backup and backup profile. DataGenerationID is the
// data the approver saw; it is checked when the approval is first bound.
// BoundOperationID is set once, by the first accepted operation that reaches
// its destructive step, and never changes after that.
type DestructiveApprovalRecord struct {
	ID               string     `json:"id"`
	Action           string     `json:"action"`
	ServerID         string     `json:"server_id"`
	EnvironmentID    string     `json:"environment_id"`
	PlanFingerprint  string     `json:"plan_fingerprint"`
	DataGenerationID string     `json:"data_generation_id,omitempty"`
	Approver         string     `json:"approver"`
	CreatedAt        time.Time  `json:"created_at"`
	ExpiresAt        time.Time  `json:"expires_at"`
	BoundOperationID string     `json:"bound_operation_id,omitempty"`
	BoundAt          *time.Time `json:"bound_at,omitempty"`
	RevokedAt        *time.Time `json:"revoked_at,omitempty"`
	RevokedBy        string     `json:"revoked_by,omitempty"`
}

// CreateDestructiveApproval persists a new, unbound approval.
func (s *BoltStore) CreateDestructiveApproval(record DestructiveApprovalRecord) error {
	if !destructiveApprovalValid(record) || record.BoundOperationID != "" || record.BoundAt != nil || record.RevokedAt != nil {
		return ErrApprovalInvalid
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode destructive approval: %w", err)
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		bucket, err := tx.CreateBucketIfNotExists(destructiveApprovalsBucket)
		if err != nil {
			return err
		}
		if bucket.Get([]byte(record.ID)) != nil {
			return ErrApprovalExists
		}
		return bucket.Put([]byte(record.ID), encoded)
	})
}

// GetDestructiveApproval returns one approval for trusted controller code.
func (s *BoltStore) GetDestructiveApproval(id string) (DestructiveApprovalRecord, error) {
	if !approvalIDPattern.MatchString(id) {
		return DestructiveApprovalRecord{}, ErrApprovalNotFound
	}
	var record DestructiveApprovalRecord
	err := s.db.View(func(tx *bolt.Tx) error {
		var err error
		record, err = readDestructiveApproval(tx.Bucket(destructiveApprovalsBucket), id)
		return err
	})
	return record, err
}

// BindDestructiveApproval binds the approval to operationID in one write
// transaction. Binding again to the same operation is idempotent. A revoked,
// expired or differently bound approval is refused and left unchanged.
func (s *BoltStore) BindDestructiveApproval(id, operationID string, now time.Time) (DestructiveApprovalRecord, error) {
	if !approvalIDPattern.MatchString(id) || strings.TrimSpace(operationID) == "" || now.IsZero() {
		return DestructiveApprovalRecord{}, ErrApprovalInvalid
	}
	var record DestructiveApprovalRecord
	err := s.db.Update(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(destructiveApprovalsBucket)
		var err error
		if record, err = readDestructiveApproval(bucket, id); err != nil {
			return err
		}
		if err := approvalUsableAt(record, now); err != nil {
			return err
		}
		if record.BoundOperationID != "" {
			return boundToSameOperation(record, operationID)
		}
		boundAt := now.UTC()
		record.BoundOperationID = operationID
		record.BoundAt = &boundAt
		return putDestructiveApproval(bucket, record)
	})
	if err != nil {
		return DestructiveApprovalRecord{}, err
	}
	return record, nil
}

// RevokeDestructiveApproval is idempotent and records the trusted revoker.
func (s *BoltStore) RevokeDestructiveApproval(id, revokedBy string, now time.Time) (DestructiveApprovalRecord, error) {
	if !approvalIDPattern.MatchString(id) || !boundedText(revokedBy) || now.IsZero() {
		return DestructiveApprovalRecord{}, ErrApprovalInvalid
	}
	var record DestructiveApprovalRecord
	err := s.db.Update(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(destructiveApprovalsBucket)
		var err error
		if record, err = readDestructiveApproval(bucket, id); err != nil {
			return err
		}
		if record.RevokedAt != nil {
			return nil
		}
		revokedAt := now.UTC()
		record.RevokedAt = &revokedAt
		record.RevokedBy = revokedBy
		return putDestructiveApproval(bucket, record)
	})
	if err != nil {
		return DestructiveApprovalRecord{}, err
	}
	return record, nil
}

func readDestructiveApproval(bucket *bolt.Bucket, id string) (DestructiveApprovalRecord, error) {
	if bucket == nil {
		return DestructiveApprovalRecord{}, ErrApprovalNotFound
	}
	value := bucket.Get([]byte(id))
	if value == nil {
		return DestructiveApprovalRecord{}, ErrApprovalNotFound
	}
	var record DestructiveApprovalRecord
	if err := json.Unmarshal(value, &record); err != nil || record.ID != id {
		return DestructiveApprovalRecord{}, fmt.Errorf("%w: decode destructive approval", ErrCorruptStore)
	}
	return record, nil
}

func putDestructiveApproval(bucket *bolt.Bucket, record DestructiveApprovalRecord) error {
	encoded, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode destructive approval: %w", err)
	}
	return bucket.Put([]byte(record.ID), encoded)
}

// approvalUsableAt reports why an approval cannot authorize work at now.
func approvalUsableAt(record DestructiveApprovalRecord, now time.Time) error {
	if record.RevokedAt != nil {
		return ErrApprovalRevoked
	}
	if !now.Before(record.ExpiresAt) {
		return ErrApprovalExpired
	}
	return nil
}

func boundToSameOperation(record DestructiveApprovalRecord, operationID string) error {
	if record.BoundOperationID != operationID {
		return ErrApprovalBoundToOther
	}
	return nil
}

func destructiveApprovalValid(record DestructiveApprovalRecord) bool {
	return approvalIDPattern.MatchString(record.ID) && destructiveApprovalAction(record.Action) &&
		approvalScopeValid(record) && approvalLifetimeValid(record)
}

func destructiveApprovalAction(action string) bool {
	return action == "server.destroy" || action == "server.restore"
}

func approvalScopeValid(record DestructiveApprovalRecord) bool {
	return boundedText(record.ServerID) && boundedText(record.EnvironmentID) &&
		approvalFingerprint.MatchString(record.PlanFingerprint) && boundedText(record.Approver)
}

func approvalLifetimeValid(record DestructiveApprovalRecord) bool {
	return !record.CreatedAt.IsZero() && record.ExpiresAt.After(record.CreatedAt) && len(record.DataGenerationID) <= 200
}

func boundedText(value string) bool {
	return strings.TrimSpace(value) != "" && len(value) <= 200
}
