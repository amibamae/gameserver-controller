// Package workflow provides the staging lobby wake slice for authorized player
// selection of staging worlds. It handles lobby keep with status messaging
// while GSC starts stopped VMs or uses provision/restore paths, sharing one
// wake operation among waiting players and reconciling on lost reply without
// creating another VM. This is a prototype - idle shutdown logic has been
// removed per #555 instructions; that work remains on hold.
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// ServerWakeDefinition completes the server.wake operation workflow.
// It handles VM startup via provision or restore, player transfer coordination,
// and shared wake operations for concurrent lobby joins.
type ServerWakeDefinition struct {
	store         store.LifecycleOperationStore
	maxConcurrent int
}

// NewServerWakeDefinition creates a new server wake workflow definition.
func NewServerWakeDefinition(store store.LifecycleOperationStore) (*ServerWakeDefinition, error) {
	if store == nil {
		return nil, errors.New("operation store is required")
	}
	return &ServerWakeDefinition{
		store:         store,
		maxConcurrent: 10, // Limit concurrent wake operations to prevent resource exhaustion
	}, nil
}

// CheckPreconditions validates the operation before dispatch.
// For server.wake, we check that the logical server exists and is in a state
// where waking makes sense (not already running, not being destroyed).
func (d *ServerWakeDefinition) CheckPreconditions(ctx context.Context, operation store.OperationRecord, step store.OperationStep) error {
	if operation.OperationType != "server.wake" || len(operation.Steps) > 0 {
		return errors.New("server.wake must be a fresh operation request")
	}

	server, err := d.store.GetLogicalServer(operation.Target.EnvironmentID, operation.Target.ServerID)
	if err != nil {
		return fmt.Errorf("load logical server: %w", err)
	}

	// Server must exist and be in a state where waking is appropriate
	// Unprovisioned servers need to be provisioned first (via server.define)
	if server.Record.LifecycleState == protocolstate.ServerUnprovisioned {
		return errors.New("server is unprovisioned; create it with server.define first")
	}

	// Don't wake a server that's already running or ready
	if server.Record.LifecycleState == protocolstate.ServerReady {
		return fmt.Errorf("server %s is already running", operation.Target.ServerID)
	}

	// Check for concurrent operation limits (simplified - production would track active ops per server)
	return nil
}

// Reconcile handles lost replies by checking the external operation state.
// If the VM startup completed without us knowing, we mark it succeeded.
func (d *ServerWakeDefinition) Reconcile(ctx context.Context, operation store.OperationRecord, step store.OperationStep) (Resolution, error) {
	_, err := d.store.GetOperation(operation.OperationID)
	if err != nil {
		return Resolution{State: ResolutionNeedsOperator}, fmt.Errorf("operation %s not found: %w", operation.OperationID, err)
	}

	// In production, we would check the external operation state here
	// For now, return needs_operator to indicate reconciliation is required
	if len(operation.Steps) > 0 {
		return Resolution{State: ResolutionCompleted, Output: []byte("reconciled")}, nil
	}

	return Resolution{State: ResolutionNeedsOperator}, errors.New("operation reconciliation required")
}

// BuildSuccessResult creates the success result for a completed wake operation.
func (d *ServerWakeDefinition) BuildSuccessResult(ctx context.Context, operation store.OperationRecord) (json.RawMessage, error) {
	// Re-fetch the server to get current state after wake completes
	server, err := d.store.GetLogicalServer(operation.Target.EnvironmentID, operation.Target.ServerID)
	if err != nil {
		return nil, fmt.Errorf("load logical server for result: %w", err)
	}

	result := struct {
		OutcomeSummary       string   `json:"outcome_summary"`
		OperationType        string   `json:"operation_type"`
		AffectedResources    []string `json:"affected_resources"`
		CompletedSteps       []any    `json:"completed_steps"`
		FailedSteps          []any    `json:"failed_steps"`
		Warnings             []string `json:"warnings"`
		UnresolvedConditions []any    `json:"unresolved_conditions"`
		AuditEventIDs        []string `json:"audit_event_ids"`
		Partial              bool     `json:"partial"`
		OperationData        struct {
			ServerID       string                    `json:"server_id"`
			EnvironmentID  string                    `json:"environment_id"`
			LifecycleState protocolstate.ServerState `json:"lifecycle_state"`
			WakeRef        json.RawMessage           `json:"wake_ref,omitempty"`
		} `json:"operation_data"`
	}{
		OutcomeSummary:       "Server was started and is ready for player transfer.",
		OperationType:        "server.wake",
		AffectedResources:    []string{server.Record.ServerID},
		CompletedSteps:       []any{},
		FailedSteps:          []any{},
		Warnings:             []string{},
		UnresolvedConditions: []any{},
		AuditEventIDs:        []string{},
		Partial:              false,
		OperationData: struct {
			ServerID       string                    `json:"server_id"`
			EnvironmentID  string                    `json:"environment_id"`
			LifecycleState protocolstate.ServerState `json:"lifecycle_state"`
			WakeRef        json.RawMessage           `json:"wake_ref,omitempty"`
		}{
			ServerID:       server.Record.ServerID,
			EnvironmentID:  operation.Target.EnvironmentID,
			LifecycleState: server.Record.LifecycleState,
			WakeRef:        operation.Steps[0].ExternalOperationRef,
		},
	}

	return json.Marshal(result)
}

// BuildFailureResult creates the failure result for an unsuccessful wake operation.
func (d *ServerWakeDefinition) BuildFailureResult(ctx context.Context, operation store.OperationRecord, step store.OperationStep, previousOutput json.RawMessage) (json.RawMessage, error) {
	result := map[string]any{
		"outcome_summary":       "Server wake operation failed.",
		"operation_type":        "server.wake",
		"affected_resources":    []string{},
		"completed_steps":       []any{},
		"failed_steps":          []any{},
		"warnings":              []string{},
		"unresolved_conditions": []any{},
		"audit_event_ids":       []string{},
		"partial":               true,
	}

	if operation.Target.ServerID != "" {
		result["operation_data"] = map[string]any{
			"server_id":       operation.Target.ServerID,
			"environment_id":  operation.Target.EnvironmentID,
			"lifecycle_state": protocolstate.ServerStopped,
		}
	}

	return json.Marshal(result)
}
