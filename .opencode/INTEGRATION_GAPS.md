# Integration Gaps for Staging Lobby Wake Slice

## Current State

The staging lobby wake prototype (`internal/workflow/staging_lobby.go`) has been implemented with:
- LobbyWake struct and HandleLobbyRequest method
- Proper status mapping from terminal operation states
- Shared wake reference among concurrent players
- **Idle shutdown logic removed** (owned by #555, remains on hold)

## Required Entry Point Wiring

To wire staging-only wake through the real durable operation path, the following changes are needed:

### 1. Register `server.wake` Operation Type

File: `internal/controllerruntime/runtime.go`

**Current State:**
```go
var RegisteredOperationTypes = []string{"server.define"}
```

**Required Change:**
Add `"server.wake"` to the slice so the controller accepts this operation type:
```go
var RegisteredOperationTypes = []string{"server.define", "server.wake"}
```

### 2. Register Workflow Definition for `server.wake`

File: `internal/workflow/definitions.go` (create if needed) or register in the runtime

The controller's `runtime.Accept()` method calls `service.Accept()` which then queues the operation via `r.runner.submit()`. For `server.wake` to be queued and run through `workflow.Engine.Run()`, we need to:

1. Create a workflow definition for `server.wake` that uses our `LobbyWake` handler
2. Register it with the engine's definitions
3. The definition needs to project the operation's lifecycle state

### 3. Wire Lobby Wake Handler into Runtime

The `runtime.go` file currently only registers `server.define` workflow. We need to:

- Create a new workflow definition that accepts a `LobbyRequest` 
- Returns an `LobbyResult` with proper operation type `server.wake`
- Register this definition so the engine can run it via its step runner

### Current Controller Entry Point Flow

The real durable path is:

1. **HTTP Endpoint**: `POST /v1/servers/{server_id}/operations` (internal/managementapi/servers.go)
2. **Controller API**: `runtime.Accept()` validates and queues the operation (internal/controllerruntime/api.go)
3. **Workflow Engine**: Operations are submitted to `r.runner.submit()` which queues them for `workflow.Engine.Run()`

Currently, only `server.define` is registered. To wire staging wake through:

1. Add `server.wake` to `RegisteredOperationTypes`
2. Create and register a workflow definition for `server.wake` that uses LobbyWake
3. The engine will then run the operation when submitted via the real HTTP endpoint

## What's Missing

### Gap 1: Workflow Definition Registration

Currently there's no workflow definition registration for `server.wake`. We need to:

- Create a workflow definition that wraps `LobbyWake.HandleLobbyRequest()`
- Register it in the definitions registry so the engine can advance it
- Handle lifecycle projection (updating LogicalServer state)

### Gap 2: Operation Type Support Check

The controller checks `SupportsOperation()` before accepting. This will pass once we add to `RegisteredOperationTypes`, but we also need to ensure the workflow definition exists when the runtime is built.

### Gap 3: Adapter Integration for Wake Steps

For operations that use adapters (provision/restore paths), the operation steps need adapter invocations. For lobby wake, this may be a no-op if the server is already stopped and ready to wake - just updating state.

## Testing Strategy

Once wired through the real entry point, test scenarios:

1. **Concurrent Joins**: Multiple players call `/v1/servers/{server_id}/operations` with `operation_type="server.wake"` - should share one operation
2. **Lost Reply Verification**: When a request to wake times out, reconciling doesn't create another VM (check operation status stays same)
3. **Transfer Readiness**: Verify transfer requires fresh readiness and exact still-waiting connection check

## Next Steps

1. Add `server.wake` to `RegisteredOperationTypes` in runtime.go
2. Create workflow definition for server.wake (likely a simple lifecycle projector)
3. Register the definition in the engine
4. Wire LobbyWake handler into the workflow engine step runner
5. Test with fake adapters to verify concurrent joins share operation
