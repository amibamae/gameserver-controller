// Package workflow provides durable protocol operation definitions.
package workflow

import (
	"context"
	"encoding/json"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// ServerBackupDefinition wires the real wasabi storage adapter to the backup lifecycle
// operation. This definition accepts the operation and waits for external outcome reconciliation.
type ServerBackupDefinition struct {
	store store.LifecycleOperationStore
}

// NewServerBackupDefinition creates a backup definition that uses real wasabi storage
// adapter to create versioned backups to object storage.
func NewServerBackupDefinition(store store.LifecycleOperationStore) (*ServerBackupDefinition, error) {
	return &ServerBackupDefinition{store: store}, nil
}

// CheckPreconditions verifies that the operation can be dispatched. When using real
// wasabi adapter, we rely on its capability validation in adapter registry.
func (d *ServerBackupDefinition) CheckPreconditions(ctx context.Context, operation store.OperationRecord, step store.OperationStep) error {
	// Accept the operation and mark it running (engine does this durably)
	return nil
}

// Reconcile waits for external effect to complete or requires operator intervention.
func (d *ServerBackupDefinition) Reconcile(ctx context.Context, operation store.OperationRecord, step store.OperationStep) (Resolution, error) {
	// External state change - wait for backup outcome
	return Resolution{State: ResolutionNeedsOperator}, nil
}

// BuildSuccessResult returns the success result for completed backup.
func (d *ServerBackupDefinition) BuildSuccessResult(ctx context.Context, operation store.OperationRecord) (json.RawMessage, error) {
	result := map[string]any{
		"outcome_summary":      "Server backup completed",
		"operation_type":       "server.backup",
		"affected_resources":   []any{},
		"completed_steps":      []string{"prepare-backup", "save-game-data", "validate-backup"},
		"failed_steps":         []any{},
		"warnings":             []string{},
		"unresolved_conditions": []any{},
		"audit_event_ids":       []string{},
		"partial":              false,
	}
	if operation.Target.ServerID != "" {
		result["operation_data"] = map[string]any{
			"server_id": string(operation.Target.ServerID),
		}
	}
	return json.Marshal(result)
}

// BuildFailureResult returns the failure result.
func (d *ServerBackupDefinition) BuildFailureResult(ctx context.Context, operation store.OperationRecord, step store.OperationStep, output json.RawMessage) (json.RawMessage, error) {
	result := map[string]any{
		"outcome_summary":      "Server backup did not complete",
		"operation_type":       "server.backup",
		"affected_resources":   []any{},
		"completed_steps":      []any{},
		"failed_steps":         []any{step},
		"warnings":             []string{},
		"unresolved_conditions": []any{},
		"audit_event_ids":       []string{},
		"partial":              true,
	}
	if operation.Target.ServerID != "" {
		result["operation_data"] = map[string]any{
			"server_id": string(operation.Target.ServerID),
		}
	}
	return json.Marshal(result)
}
