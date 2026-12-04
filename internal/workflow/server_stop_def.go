// Package workflow provides durable protocol operation definitions.
package workflow

import (
	"context"
	"encoding/json"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// ServerStopDefinition wires the hosting/execution adapter to the stop lifecycle
// operation. This definition accepts the operation and waits for external outcome reconciliation.
type ServerStopDefinition struct {
	store store.LifecycleOperationStore
}

// NewServerStopDefinition creates a stop definition that uses execution adapters
// to gracefully stop game servers on provisioned hosts.
func NewServerStopDefinition(store store.LifecycleOperationStore) (*ServerStopDefinition, error) {
	return &ServerStopDefinition{store: store}, nil
}

// CheckPreconditions verifies that the operation can be dispatched. When using real
// execution adapters, we rely on their capability validation in adapter registry.
func (d *ServerStopDefinition) CheckPreconditions(ctx context.Context, operation store.OperationRecord, step store.OperationStep) error {
	// Accept the operation and mark it running (engine does this durably)
	return nil
}

// Reconcile waits for external effect to complete or requires operator intervention.
func (d *ServerStopDefinition) Reconcile(ctx context.Context, operation store.OperationRecord, step store.OperationStep) (Resolution, error) {
	// External state change - wait for graceful shutdown outcome
	return Resolution{State: ResolutionNeedsOperator}, nil
}

// BuildSuccessResult returns the success result for completed stop.
func (d *ServerStopDefinition) BuildSuccessResult(ctx context.Context, operation store.OperationRecord) (json.RawMessage, error) {
	result := map[string]any{
		"outcome_summary":      "Server stopped gracefully",
		"operation_type":       "server.stop",
		"affected_resources":   []any{},
		"completed_steps":      []string{"drain-players", "stop-game", "verify-stopped"},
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
func (d *ServerStopDefinition) BuildFailureResult(ctx context.Context, operation store.OperationRecord, step store.OperationStep, output json.RawMessage) (json.RawMessage, error) {
	result := map[string]any{
		"outcome_summary":      "Server stop did not complete",
		"operation_type":       "server.stop",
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
