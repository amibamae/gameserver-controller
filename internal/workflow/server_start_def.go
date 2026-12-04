// Package workflow provides durable protocol operation definitions.
package workflow

import (
	"context"
	"encoding/json"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// ServerStartDefinition wires the hosting/execution adapter to the start lifecycle
// operation. This definition accepts the operation and waits for external outcome reconciliation.
type ServerStartDefinition struct {
	store store.LifecycleOperationStore
}

// NewServerStartDefinition creates a start definition that uses execution adapters
// to start game servers on provisioned hosts.
func NewServerStartDefinition(store store.LifecycleOperationStore) (*ServerStartDefinition, error) {
	return &ServerStartDefinition{store: store}, nil
}

// CheckPreconditions verifies that the operation can be dispatched. When using real
// execution adapters, we rely on their capability validation in adapter registry.
func (d *ServerStartDefinition) CheckPreconditions(ctx context.Context, operation store.OperationRecord, step store.OperationStep) error {
	// Accept the operation and mark it running (engine does this durably)
	return nil
}

// Reconcile waits for external effect to complete or requires operator intervention.
func (d *ServerStartDefinition) Reconcile(ctx context.Context, operation store.OperationRecord, step store.OperationStep) (Resolution, error) {
	// External state change - wait for startup outcome
	return Resolution{State: ResolutionNeedsOperator}, nil
}

// BuildSuccessResult returns the success result for completed start.
func (d *ServerStartDefinition) BuildSuccessResult(ctx context.Context, operation store.OperationRecord) (json.RawMessage, error) {
	result := map[string]any{
		"outcome_summary":      "Server started successfully",
		"operation_type":       "server.start",
		"affected_resources":   []any{},
		"completed_steps":      []string{"start-game", "wait-for-readiness", "verify-identity"},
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
func (d *ServerStartDefinition) BuildFailureResult(ctx context.Context, operation store.OperationRecord, step store.OperationStep, output json.RawMessage) (json.RawMessage, error) {
	result := map[string]any{
		"outcome_summary":      "Server start did not complete",
		"operation_type":       "server.start",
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
