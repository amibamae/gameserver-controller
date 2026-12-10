// Package approval grants and checks operator approvals for destructive
// server operations (protocol/security.md section 4).
//
// An approval binds one exact plan: the action, logical server, environment,
// concrete instance, selected backup and backup profile, summarized as a plan
// fingerprint, together with the approver, an expiry, and the data generation
// the approver saw. A planning check never consumes an approval. The first
// accepted operation that reaches its destructive step binds the approval
// durably; that operation may recheck it on every retry, and no other
// operation can use it.
package approval

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/gowebpki/jcs"

	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/workflow"
)

// MaxLifetime caps how long an approval stays usable after it is granted.
const MaxLifetime = 24 * time.Hour

const (
	actionDestroy = "server.destroy"
	actionRestore = "server.restore"
)

var (
	ErrApprovalRequired   = errors.New("this destructive operation requires an approval_id")
	ErrPlanMismatch       = errors.New("the approval does not match this exact plan")
	ErrGenerationMismatch = errors.New("the server's data generation changed after approval")
	ErrInvalidGrant       = errors.New("invalid approval grant")
)

type approvalStore interface {
	CreateDestructiveApproval(store.DestructiveApprovalRecord) error
	GetDestructiveApproval(string) (store.DestructiveApprovalRecord, error)
	BindDestructiveApproval(string, string, time.Time) (store.DestructiveApprovalRecord, error)
}

// Plan is the exact destructive plan an operator approves.
type Plan struct {
	Action           string
	ServerID         string
	EnvironmentID    string
	InstanceRef      json.RawMessage
	BackupID         string
	BackupProfile    string
	DataGenerationID string
}

// Grant asks for an approval of one plan by a named approver.
type Grant struct {
	Plan     Plan
	Approver string
	Lifetime time.Duration
}

// Manager grants approvals and implements workflow.ServerDestroyAuthorizer
// and workflow.ServerRestoreAuthorizer.
type Manager struct {
	store  approvalStore
	now    func() time.Time
	random io.Reader
}

var (
	_ workflow.ServerDestroyAuthorizer = (*Manager)(nil)
	_ workflow.ServerRestoreAuthorizer = (*Manager)(nil)
)

// NewManager uses the system clock and crypto/rand.
func NewManager(approvals approvalStore) (*Manager, error) {
	return newManager(approvals, time.Now, rand.Reader)
}

func newManager(approvals approvalStore, now func() time.Time, random io.Reader) (*Manager, error) {
	if approvals == nil || now == nil || random == nil {
		return nil, errors.New("approval store, clock and randomness are required")
	}
	return &Manager{store: approvals, now: now, random: random}, nil
}

// Grant records a new, unbound approval and returns it.
func (m *Manager) Grant(request Grant) (store.DestructiveApprovalRecord, error) {
	if request.Lifetime <= 0 || request.Lifetime > MaxLifetime {
		return store.DestructiveApprovalRecord{}, fmt.Errorf("%w: lifetime must be positive and at most %s", ErrInvalidGrant, MaxLifetime)
	}
	if !backupProfileMatchesAction(request.Plan) {
		return store.DestructiveApprovalRecord{}, fmt.Errorf("%w: server.destroy needs a backup profile and server.restore takes none", ErrInvalidGrant)
	}
	fingerprint, err := planFingerprint(request.Plan)
	if err != nil {
		return store.DestructiveApprovalRecord{}, err
	}
	id := make([]byte, 16)
	if _, err := io.ReadFull(m.random, id); err != nil {
		return store.DestructiveApprovalRecord{}, fmt.Errorf("generate approval id: %w", err)
	}
	now := m.now().UTC()
	record := store.DestructiveApprovalRecord{
		ID: hex.EncodeToString(id), Action: request.Plan.Action, ServerID: request.Plan.ServerID,
		EnvironmentID: request.Plan.EnvironmentID, PlanFingerprint: fingerprint,
		DataGenerationID: request.Plan.DataGenerationID, Approver: request.Approver,
		CreatedAt: now, ExpiresAt: now.Add(request.Lifetime),
	}
	if err := m.store.CreateDestructiveApproval(record); err != nil {
		return store.DestructiveApprovalRecord{}, err
	}
	return record, nil
}

// AuthorizeServerDestroy checks the approval named by a server.destroy
// request against the exact server and verified backup.
func (m *Manager) AuthorizeServerDestroy(ctx context.Context, _ string, approvalID string, operation store.OperationRecord, server store.LogicalServer, backup workflow.VerifiedServerBackup) error {
	plan := currentPlan(actionDestroy, server, backup.BackupID)
	plan.BackupProfile = backup.StorageProfile
	return m.authorize(ctx, approvalID, operation, plan)
}

// AuthorizeServerRestore checks the approval named by a server.restore
// request that replaces existing data.
func (m *Manager) AuthorizeServerRestore(ctx context.Context, _ string, approvalID string, operation store.OperationRecord, server store.LogicalServer, backupID string) error {
	return m.authorize(ctx, approvalID, operation, currentPlan(actionRestore, server, backupID))
}

func currentPlan(action string, server store.LogicalServer, backupID string) Plan {
	return Plan{Action: action, ServerID: server.ServerID, EnvironmentID: server.EnvironmentID,
		InstanceRef: server.InstanceRef, BackupID: backupID, DataGenerationID: server.DataGenerationID}
}

// authorize checks the plan, revocation and expiry. An operation record
// without steps is still being planned and is not yet durable, so the check
// does not bind. Once the operation has steps, the first check binds the
// approval to it, after confirming the data generation the approver saw.
func (m *Manager) authorize(ctx context.Context, approvalID string, operation store.OperationRecord, plan Plan) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if approvalID == "" {
		return ErrApprovalRequired
	}
	record, err := m.store.GetDestructiveApproval(approvalID)
	if err != nil {
		return err
	}
	if err := matchesPlan(record, plan); err != nil {
		return err
	}
	if err := usableFor(record, operation.OperationID, m.now()); err != nil {
		return err
	}
	if record.BoundOperationID == operation.OperationID {
		return nil
	}
	if record.DataGenerationID != plan.DataGenerationID {
		return ErrGenerationMismatch
	}
	if len(operation.Steps) == 0 {
		return nil
	}
	_, err = m.store.BindDestructiveApproval(approvalID, operation.OperationID, m.now())
	return err
}

func matchesPlan(record store.DestructiveApprovalRecord, plan Plan) error {
	fingerprint, err := planFingerprint(plan)
	if err != nil {
		return ErrPlanMismatch
	}
	if record.Action != plan.Action || record.PlanFingerprint != fingerprint {
		return ErrPlanMismatch
	}
	return nil
}

// usableFor reports why the approval cannot be used by operationID at now.
func usableFor(record store.DestructiveApprovalRecord, operationID string, now time.Time) error {
	if record.RevokedAt != nil {
		return store.ErrApprovalRevoked
	}
	if !now.Before(record.ExpiresAt) {
		return store.ErrApprovalExpired
	}
	if record.BoundOperationID != "" && record.BoundOperationID != operationID {
		return store.ErrApprovalBoundToOther
	}
	return nil
}

// planFingerprint is the SHA-256 of the RFC 8785 canonical JSON of the
// plan's bound fields. The data generation is checked separately because a
// restore legitimately clears it once its own overwrite has started.
func planFingerprint(plan Plan) (string, error) {
	if !planComplete(plan) {
		return "", fmt.Errorf("%w: action, server, environment, instance and backup are required", ErrInvalidGrant)
	}
	if !json.Valid(plan.InstanceRef) {
		return "", fmt.Errorf("%w: instance reference is not JSON", ErrInvalidGrant)
	}
	encoded, err := json.Marshal(map[string]any{
		"action": plan.Action, "server_id": plan.ServerID, "environment_id": plan.EnvironmentID,
		"instance_ref": plan.InstanceRef, "backup_id": plan.BackupID, "backup_profile": plan.BackupProfile,
	})
	if err != nil {
		return "", fmt.Errorf("encode approval plan: %w", err)
	}
	canonical, err := jcs.Transform(encoded)
	if err != nil {
		return "", fmt.Errorf("canonicalize approval plan: %w", err)
	}
	digest := sha256.Sum256(canonical)
	return hex.EncodeToString(digest[:]), nil
}

func planComplete(plan Plan) bool {
	return planTargetComplete(plan) && len(plan.InstanceRef) > 0 && plan.BackupID != ""
}

func planTargetComplete(plan Plan) bool {
	return (plan.Action == actionDestroy || plan.Action == actionRestore) && plan.ServerID != "" && plan.EnvironmentID != ""
}

// backupProfileMatchesAction mirrors what each workflow passes at check time:
// destroy binds the verified backup's storage profile, restore binds none.
func backupProfileMatchesAction(plan Plan) bool {
	if plan.Action == actionDestroy {
		return plan.BackupProfile != ""
	}
	return plan.BackupProfile == ""
}
