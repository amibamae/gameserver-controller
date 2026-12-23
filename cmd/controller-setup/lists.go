package main

import (
	"errors"
	"io"
	"path/filepath"
	"time"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// States of a listed key or approval. A bound approval can be used only by the
// operation it is bound to.
const (
	stateActive  = "active"
	stateBound   = "bound"
	stateExpired = "expired"
	stateRevoked = "revoked"
)

type listedKey struct {
	State string `json:"state"`
	store.ManagementAPIKeySummary
}

type listedApproval struct {
	State string `json:"state"`
	store.DestructiveApprovalRecord
}

// listKeys prints every API key with its state at now.
func listKeys(databasePath string, stdout io.Writer, now time.Time) error {
	return withReadOnlyStore(databasePath, func(db *store.BoltStore) error {
		keys, err := db.ListManagementAPIKeys()
		if err != nil {
			return err
		}
		listed := make([]listedKey, 0, len(keys))
		for _, key := range keys {
			listed = append(listed, listedKey{credentialState(key.RevokedAt, key.ExpiresAt, now), key})
		}
		return writeJSON(stdout, struct {
			CheckedAt time.Time   `json:"checked_at"`
			Keys      []listedKey `json:"api_keys"`
		}{now.UTC(), listed})
	})
}

// listApprovals prints every destructive approval with its state at now.
func listApprovals(databasePath string, stdout io.Writer, now time.Time) error {
	return withReadOnlyStore(databasePath, func(db *store.BoltStore) error {
		approvals, err := db.ListDestructiveApprovals()
		if err != nil {
			return err
		}
		listed := make([]listedApproval, 0, len(approvals))
		for _, approval := range approvals {
			listed = append(listed, listedApproval{approvalState(approval, now), approval})
		}
		return writeJSON(stdout, struct {
			CheckedAt time.Time        `json:"checked_at"`
			Approvals []listedApproval `json:"approvals"`
		}{now.UTC(), listed})
	})
}

func withReadOnlyStore(databasePath string, use func(*store.BoltStore) error) error {
	db, err := store.OpenBoltReadOnly(filepath.Clean(databasePath))
	if err != nil {
		return err
	}
	return errors.Join(use(db), db.Close())
}

// credentialState uses the same rules as authentication: revocation is final,
// and a credential has expired from the instant of its expiry.
func credentialState(revokedAt *time.Time, expiresAt, now time.Time) string {
	if revokedAt != nil {
		return stateRevoked
	}
	if !now.Before(expiresAt) {
		return stateExpired
	}
	return stateActive
}

func approvalState(approval store.DestructiveApprovalRecord, now time.Time) string {
	state := credentialState(approval.RevokedAt, approval.ExpiresAt, now)
	if state == stateActive && approval.BoundOperationID != "" {
		return stateBound
	}
	return state
}
