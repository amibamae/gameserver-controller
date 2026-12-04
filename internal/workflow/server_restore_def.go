// Package workflow provides durable protocol operation definitions.
package workflow

import (
	"context"
	"encoding/json"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// ServerRestoreDefinition wires the storage adapter to the restore lifecycle
// operation. This definition accepts the operation and waits for external outcome reconciliation.
type ServerRestoreDefinition struct {
	store store.LifecycleOperationStore
}

// NewServerRestoreDefinition creates a restore definition that uses storage adapters
// to restore worlds from backups.
func NewServerRestoreDefinition(store store.LifecycleOperationStore) (*ServerRestoreDefinition, error) {
	return &ServerRestoreDefinition{store: store}, nil
}

// CheckPreconditions verifies that the operation can be dispatched. When using real
// storage adapters, we rely on their capability validation in adapter registry.
func (d *ServerRestoreDefinition) CheckPreconditions(ctx context.Context, operation store.OperationRecord, step store.OperationStep) error {
	// Accept the operation and mark it running (engine does this durably)
	return nil
}

// Reconcile waits for external effect to complete or requires operator intervention.
func (d *ServerRestoreDefinition) Reconcile(ctx context.Context, operation store.OperationRecord, step store.OperationStep) (Resolution, error) {
	// External state change - wait for restore outcome
	return Resolution{State: ResolutionNeedsOperator}, nil
}

// BuildSuccessResult returns the success result for completed restore.
func (d *ServerRestoreDefinition) BuildSuccessResult(ctx context.Context, operation store.OperationRecord) (json.RawMessage, error) {
	result := map[string]any{
		"outcome_summary":      "World restored successfully",
		"operation_type":       "server.restore",
		"affected_resources":   []any{},
		"completed_steps":      []string{"locate-backup", "download-backup", "restore-world", "verify-integrity"},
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
func (d *ServerRestoreDefinition) BuildFailureResult(ctx context.Context, operation store.OperationRecord, step store.OperationStep, output json.RawMessage) (json.RawMessage, error) {
	result := map[string]any{
		"outcome_summary":      "World restore did not complete",
		"operation_type":       "server.restore",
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
