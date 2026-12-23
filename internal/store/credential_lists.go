package store

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	bolt "go.etcd.io/bbolt"
)

// ManagementAPIKeySummary describes an API key for a local operator. It has no
// verifier field, so a listing cannot expose one.
type ManagementAPIKeySummary struct {
	ID        string               `json:"id"`
	ActorID   string               `json:"actor_id"`
	Audience  string               `json:"audience"`
	Scopes    []ManagementAPIScope `json:"scopes"`
	CreatedAt time.Time            `json:"created_at"`
	ExpiresAt time.Time            `json:"expires_at"`
	CreatedBy string               `json:"created_by"`
	RevokedAt *time.Time           `json:"revoked_at,omitempty"`
	RevokedBy string               `json:"revoked_by,omitempty"`
}

// ListManagementAPIKeys returns every stored API key, oldest first, including
// revoked and expired ones. It decodes the whole record, so a key that
// authentication and revocation cannot read is not listed as usable.
func (s *BoltStore) ListManagementAPIKeys() ([]ManagementAPIKeySummary, error) {
	records, err := listRecords(s.db, managementAPIKeysBucket, "management API key",
		func(key ManagementAPIKeyRecord) string { return key.ID })
	if err != nil {
		return nil, err
	}
	keys := make([]ManagementAPIKeySummary, 0, len(records))
	for _, key := range records {
		keys = append(keys, ManagementAPIKeySummary{ID: key.ID, ActorID: key.ActorID, Audience: key.Audience, Scopes: key.Scopes,
			CreatedAt: key.CreatedAt, ExpiresAt: key.ExpiresAt, CreatedBy: key.CreatedBy, RevokedAt: key.RevokedAt, RevokedBy: key.RevokedBy})
	}
	slices.SortStableFunc(keys, func(a, b ManagementAPIKeySummary) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return keys, nil
}

// ListDestructiveApprovals returns every stored approval, oldest first,
// including bound, revoked and expired ones.
func (s *BoltStore) ListDestructiveApprovals() ([]DestructiveApprovalRecord, error) {
	approvals, err := listRecords(s.db, destructiveApprovalsBucket, "destructive approval",
		func(approval DestructiveApprovalRecord) string { return approval.ID })
	slices.SortStableFunc(approvals, func(a, b DestructiveApprovalRecord) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return approvals, err
}

// listRecords decodes every record of a bucket in ID order. One unreadable
// record fails the whole list: an operator must not take a partial list for a
// complete one. A bucket that is created on first use can be absent.
func listRecords[T any](db *bolt.DB, name []byte, kind string, id func(T) string) ([]T, error) {
	records := []T{}
	err := db.View(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(name)
		if bucket == nil {
			return nil
		}
		return bucket.ForEach(func(key, value []byte) error {
			var record T
			if err := json.Unmarshal(value, &record); err != nil || id(record) != string(key) {
				return fmt.Errorf("%w: decode %s %q", ErrCorruptStore, kind, key)
			}
			records = append(records, record)
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	return records, nil
}
