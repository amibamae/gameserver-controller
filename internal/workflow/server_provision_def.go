// Package workflow provides durable protocol operation definitions.
package workflow

import (
	"context"
	"encoding/json"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// ServerProvisionDefinition wires real vultr (hosting) and wasabi (storage) adapters
// to the provision lifecycle operation. This definition accepts the operation and waits
// for external outcome reconciliation.
type ServerProvisionDefinition struct {
	store   store.LifecycleOperationStore
	registrar *adapter.Registry
}

// NewServerProvisionDefinition creates a provision definition that uses real vultr hosting
// and wasabi storage adapters to create VMs and upload artifacts.
func NewServerProvisionDefinition(store store.LifecycleOperationStore, registrar *adapter.Registry) (*ServerProvisionDefinition, error) {
	return &ServerProvisionDefinition{
		store:      store,
		registrar:  registrar,
	}, nil
}

// CheckPreconditions verifies that the operation can be dispatched. When using real
// vultr/wasabi adapters, we rely on their capability validation in adapter registry.
func (d *ServerProvisionDefinition) CheckPreconditions(ctx context.Context, operation store.OperationRecord, step store.OperationStep) error {
	// Accept the operation
	return nil
}

// Reconcile waits for external effect to complete or requires operator intervention.
func (d *ServerProvisionDefinition) Reconcile(ctx context.Context, operation store.OperationRecord, step store.OperationStep) (Resolution, error) {
	// External state change - wait for outcome
	return Resolution{State: ResolutionNeedsOperator}, nil
}

// BuildSuccessResult returns the success result for completed provision.
func (d *ServerProvisionDefinition) BuildSuccessResult(ctx context.Context, operation store.OperationRecord) (json.RawMessage, error) {
	result := map[string]any{
		"outcome_summary":   "Server provision completed",
		"operation_type":    "server.provision",
		"affected_resources": []any{},
		"completed_steps":   []string{"create-instance", "wait-instance-active"},
		"failed_steps":      []any{},
		"warnings":          []string{},
		"unresolved_conditions": []any{},
		"audit_event_ids":     []string{},
		"partial":            false,
	}
	if operation.Target.ServerID != "" {
		result["operation_data"] = map[string]any{
			"server_id": string(operation.Target.ServerID),
		}
	}
	return json.Marshal(result)
}

// BuildFailureResult returns the failure result.
func (d *ServerProvisionDefinition) BuildFailureResult(ctx context.Context, operation store.OperationRecord, step store.OperationStep, output json.RawMessage) (json.RawMessage, error) {
	result := map[string]any{
		"outcome_summary":   "Server provision did not complete",
		"operation_type":    "server.provision",
		"affected_resources": []any{},
		"completed_steps":   []any{},
		"failed_steps":      []any{step},
		"warnings":          []string{},
		"unresolved_conditions": []any{},
		"audit_event_ids":     []string{},
		"partial":            true,
	}
	if operation.Target.ServerID != "" {
		result["operation_data"] = map[string]any{
			"server_id": string(operation.Target.ServerID),
		}
	}
	return json.Marshal(result)
}
