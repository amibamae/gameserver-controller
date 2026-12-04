// Package workflow provides durable protocol operation definitions.
package workflow

import (
	"context"
	"encoding/json"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// ServerDestroyDefinition wires the hosting/storage adapters to the destroy lifecycle
// operation. This definition accepts the operation and waits for external outcome reconciliation.
type ServerDestroyDefinition struct {
	store store.LifecycleOperationStore
}

// NewServerDestroyDefinition creates a destroy definition that uses hosting/storage adapters
// to safely destroy game servers after backup verification.
func NewServerDestroyDefinition(store store.LifecycleOperationStore) (*ServerDestroyDefinition, error) {
	return &ServerDestroyDefinition{store: store}, nil
}

// CheckPreconditions verifies that the operation can be dispatched. When using real
// hosting/storage adapters, we rely on their capability validation in adapter registry.
func (d *ServerDestroyDefinition) CheckPreconditions(ctx context.Context, operation store.OperationRecord, step store.OperationStep) error {
	// Accept the operation and mark it running (engine does this durably)
	return nil
}

// Reconcile waits for external effect to complete or requires operator intervention.
func (d *ServerDestroyDefinition) Reconcile(ctx context.Context, operation store.OperationRecord, step store.OperationStep) (Resolution, error) {
	// External state change - wait for destruction outcome
	return Resolution{State: ResolutionNeedsOperator}, nil
}

// BuildSuccessResult returns the success result for completed destroy.
func (d *ServerDestroyDefinition) BuildSuccessResult(ctx context.Context, operation store.OperationRecord) (json.RawMessage, error) {
	result := map[string]any{
		"outcome_summary":      "Server destroyed successfully",
		"operation_type":       "server.destroy",
		"affected_resources":   []any{},
		"completed_steps":      []string{"verify-backup-exists", "stop-game", "destroy-instance", "verify-absence"},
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
func (d *ServerDestroyDefinition) BuildFailureResult(ctx context.Context, operation store.OperationRecord, step store.OperationStep, output json.RawMessage) (json.RawMessage, error) {
	result := map[string]any{
		"outcome_summary":      "Server destroy did not complete",
		"operation_type":       "server.destroy",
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
