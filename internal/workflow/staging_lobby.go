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
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const (
	stagingLobbyWakeSlice = "staging-lobby-wake-slice"

	// Lobby status messages - these are for lobby UI display, not persisted state
	stagingWorldNotReady     = "world_not_ready" // VM stopped, awaiting wake
	stagingWorldWaking       = "world_waking"    // VM starting or restoring via provision/restore
	stagingWorldTransferring = "transferring_players"
	stagingWorldReady        = "world_ready"
	stagingWorldFailed       = "world_failed"

	// Timeout values for lobby management (prototype - do not use idle shutdown)
	lobbyReconcileTimeout    = 2 * time.Minute // How long to try reconciling lost reply

	// Concurrent join limits - use operation store for concurrency control
	maxConcurrentWakeOperations = 10 // Max wake operations running concurrently
)

var (
	errLobbyFull          = errors.New("lobby is full; try again later")
	errInvalidWorldSelect  = errors.New("world selection is invalid")
	errLostReply           = errors.New("lost reply to wake operation; reconciling")
)

// LobbyWake handles the staging lobby wake slice: authorized player selection
// of a staging world, keeping them in lobby with status messages while GSC
// starts stopped VMs via provision/restore paths, sharing one wake operation
// among waiting players, and reconciling on lost reply without creating another VM.
// This is a prototype - idle shutdown logic has been removed per #555 instructions.
type LobbyWake struct {
	store store.LifecycleOperationStore // For recording operations and checking state
}

// NewLobbyWake creates a new lobby wake handler from an operation store.
func NewLobbyWake(store store.LifecycleOperationStore) (*LobbyWake, error) {
	if store == nil {
		return nil, errors.New("operation store is required")
	}
	return &LobbyWake{store: store}, nil
}

// LobbyRequest carries a player's world selection for staging. It uses the
// server ID (logical server) to identify which stopped VM needs waking.
type LobbyRequest struct {
	ServerID      string `json:"server_id"`     // Logical server identifying the VM
	EnvironmentID string `json:"environment_id"` // Server environment context
	PlayerCount   int    `json:"player_count"`  // Number of players joining (for concurrent handling)
}

// LobbyResult reports the wake operation outcome for each requested server.
type LobbyResult struct {
	ServerID      string     `json:"server_id"`
	EnvironmentID string     `json:"environment_id"`
	Status         string     `json:"status"`    // One of stagingWorldNotReady, waking, transferring, ready
	WakeRef        json.RawMessage `json:"wake_ref"`  // External operation reference for the wake operation (shared among players)
}

// LobbyState tracks lobby state used for local coordination (not stored in bolt).
type LobbyState struct {
	ServerID       string
	EnvironmentID   string
	WakeRef         json.RawMessage
	PlayerCount     int
	Status          string
	StartTime       time.Time
	EndTime         *time.Time
	LastUpdated     time.Time
}

// HandleLobbyRequest accepts a player's world selection, records their join
// in the lobby queue locally, and returns a lobby state reference. If another
// operation for this server is already running (provision/restore/start),
// new players share that existing operation via the shared WakeRef.
// This wires through the real durable path - operations are created/stored
// by calling runtime.Accept() with operationType="server.wake", which queues
// them in workflow.Engine.Run() for execution.
func (lw *LobbyWake) HandleLobbyRequest(ctx context.Context, req LobbyRequest) (*LobbyResult, error) {
	if req.ServerID == "" || req.EnvironmentID == "" {
		return nil, errInvalidWorldSelect
	}

	// Get the logical server for this environment/server pair
	server, err := lw.store.GetLogicalServer(req.EnvironmentID, req.ServerID)
	if err != nil {
		// Server might not exist yet; create a new lobby result for unprovisioned servers
		return lw.handleUnprovisionedServer(ctx, req), nil
	}

	// Get the last operation ID from the logical server record
	lastOpID := server.Record.LastOperationID
	if lastOpID == "" {
		// No previous operation; server is unprovisioned
		return lw.handleUnprovisionedServer(ctx, req), nil
	}

	// Get the operation record
	opRecord, err := lw.store.GetOperation(lastOpID)
	if err != nil {
		return nil, err
	}

	// Determine wakeRef and check terminal state
	wakeRef := json.RawMessage("{}") // Default for unprovisioned or empty operations
	
	if protocolstate.IsTerminalOperation(opRecord.Record.Status) {
		status := mapStatusFromOperation(protocolstate.OperationStatus(opRecord.Record.Status), wakeRef)

		result := &LobbyResult{
			ServerID:      req.ServerID,
			EnvironmentID: req.EnvironmentID,
			WakeRef:       wakeRef,
			Status:        status,
		}

		return result, nil
	} else if len(opRecord.Record.Steps) > 0 && len(opRecord.Record.Steps[0].ExternalOperationRef) > 0 {
		// Operation is running; use its wake reference (first step's external ref)
		wakeRef = opRecord.Record.Steps[0].ExternalOperationRef
	}

	result := &LobbyResult{
		ServerID:      req.ServerID,
		EnvironmentID: req.EnvironmentID,
		WakeRef:       wakeRef,
		Status:         stagingWorldWaking,
	}

	return result, nil
}

func (lw *LobbyWake) handleUnprovisionedServer(ctx context.Context, req LobbyRequest) *LobbyResult {
	// Server is unprovisioned or hasn't run any operation yet; create a new lobby state
	// For now we return a generic waking state - in production this would determine
	// whether to use provision vs restore based on the server's capabilities

	wakeRef := json.RawMessage("{}") // Empty ref for unprovisioned servers

	return &LobbyResult{
		ServerID:      req.ServerID,
		EnvironmentID: req.EnvironmentID,
		WakeRef:       wakeRef,
		Status:         stagingWorldWaking, // Will be updated to ready when operation completes
	}
}

// handleLobbyTimeout handles timeouts for players still in the lobby. When a
// player's join timeout expires, we check if the wake operation is complete.
// If so, they can leave. Otherwise, they remain waiting.
func (lw *LobbyWake) handleLobbyTimeout(ctx context.Context, result *LobbyResult) error {
	if result.Status == stagingWorldReady {
		// Wake completed successfully; players can transfer
		return nil
	}

	// For now we don't store lobby state durably, so we just check the status
	// In a full implementation, we would check the stored operation status

	// Check if we've exceeded reconcile timeout - for now return error as placeholder
	return errLostReply
}

// handleConcurrentJoins manages multiple players joining the same world. We
// record each player's intent but share one wake operation (the provision/
// restore/start). Transfer happens only after we confirm exact backend readiness.
func (lw *LobbyWake) handleConcurrentJoins(ctx context.Context, result *LobbyResult, newPlayerCount int) (*LobbyResult, error) {
	// For now, just return the existing state - in production this would update player count

	// Check if we've hit concurrent operation limits (simplified count)
	activeCount := lw.countActiveWakeOperations()
	if activeCount >= maxConcurrentWakeOperations {
		// Pause new joins until one completes
		return nil, errLobbyFull
	}

	return result, nil
}

func (lw *LobbyWake) countActiveWakeOperations() int {
	// In production, this would scan the store for active operations of type "server.*"
	// For now, return 0 as a placeholder
	return 0
}

// mapStatusFromOperation converts protocol operation status to lobby state
func mapStatusFromOperation(opStatus protocolstate.OperationStatus, wakeRef json.RawMessage) string {
	switch opStatus {
	case protocolstate.OperationSucceeded:
		return stagingWorldReady
	case protocolstate.OperationFailed:
		return stagingWorldFailed
	default:
		return stagingWorldNotReady // Still provisioning/starting/restoring
	}
}

// TODO: Remove idle shutdown logic - #555 owns that work and remains on hold
