# Standard Operation Catalog

**Status:** Draft, protocol version 0.21.0-draft.

This catalog defines the initial standard management operations. An implementation MUST use the operation names and semantics here when it advertises them. Vendor/game-specific operations MAY be namespaced extensions and MUST NOT redefine a standard operation.

## 1. Common rules

Every mutating request is accepted as a durable operation according to [operations.md](operations.md). The operation request is immutable after acceptance. The controller MUST persist the operation and audit record before any external side effect.

Every operation is scoped to an authenticated actor, logical server (except initial definition), and environment. The controller checks:
- Actor authentication and authorization.
- Current server state and conflicting operation locks.
- Adapter descriptors, required capabilities, and permissions.
- Environment and target-resource ownership.
- Required approvals and policy.
- Exact operation-specific parameters and schema version.

A request's `parameters` object MUST validate against the schema named in the table below. For `POST /v1/servers/{server_id}/operations`, the path `server_id` MUST equal any `server_id` in the parameters object. The target environment MUST be resolved and checked before acceptance. An implementation MUST NOT accept arbitrary unvalidated fields. Unknown fields are rejected except where the selected schema explicitly defines `extensions`.

## 2. Standard operations

| Operation type | Parameters schema | Purpose |
|---|---|---|
| `server.define` | `server-definition.schema.json` | Create a logical server record in `unprovisioned` state; no provider resource is created. |
| `server.provision` | `provision-request.schema.json` | Create a provider instance, prepare it, optionally restore one explicit backup, start, and validate. |
| `server.start` | `start-parameters.schema.json` | Start the recorded instance/runtime and validate readiness. |
| `server.stop` | `stop-parameters.schema.json` | Drain when configured, save/stop the game, and leave the logical server stopped. |
| `server.backup` | `backup-parameters.schema.json` | Capture, upload, and verify a consistent backup. |
| `server.restore` | `restore-parameters.schema.json` | Restore one explicit verified backup to a prepared target. |
| `server.destroy` | `destroy-parameters.schema.json` | Ensure a verified backup, then destroy the exact recorded instance. |

`server.replace` is intentionally not a standard 0.21.0-draft operation. Safe replacement may require simultaneous old/new instance references and cutover semantics beyond the single-current-instance model. It will be specified only after a multi-instance transition model is reviewed.

### 2.1 Optional standard operations

An optional standard operation has a reserved type, schemas and semantics, but is not one of the seven operations above that every 1.0 controller must implement. A controller that does not offer it MUST refuse it at acceptance. A controller that offers it MUST implement the semantics below exactly.

| Operation type | Parameters schema | Purpose |
|---|---|---|
| `server.recover` | `recover-parameters.schema.json` | Opt-in, same-instance recovery of an unhealthy game runtime: drain, confirmed save, clean in-place restart, fresh readiness of the new runtime, then re-registration. |

## 3. Operation semantics

### 3.1 `server.define`

Creates a logical server definition and initial lifecycle record `unprovisioned`. It MUST NOT create infrastructure, install software, or access game data. The typed result identifies the new record by `server_id` and `environment_id`, confirms its initial `unprovisioned` state, and contains no external affected resources. The management API exposes the record at `GET /v1/servers/{server_id}`. The server ID MUST be unique within the controller installation.

### 3.2 `server.provision`

Creates a new instance from a provider-supported standard OS offering, runs a pinned bootstrap revision, installs/configures the selected game release and execution unit, optionally restores the specific `restore_backup_id`, then starts and validates the runtime.

The request MUST identify the hosting adapter, region, plan, OS offering, bootstrap source/revision/digest, game release, and execution profile. A backup ID is never inferred. On partial failure, the created instance reference is retained and the operation records known side effects; automatic cleanup is not assumed safe.

### 3.3 `server.start`

Starts the current recorded execution unit on the current recorded instance. The operation MUST verify the exact instance reference before dispatch. Success requires runtime start postconditions and game readiness validation. Repeated start requests MAY return success without starting a duplicate process only when inspection confirms the runtime is already ready.

### 3.4 `server.stop`

Default behavior is `drain=true` and `force=false` when omitted. It drains new player routing when the configured proxy integration supports it, requests game-native save/flush, gracefully stops the execution unit, and confirms termination. Force stop is not a default behavior. If force stop is supported, it requires a separate capability, permission, explicit `force=true` parameter, and a valid `approval_id`; the parameter schema rejects `force=true` without an approval reference. Environment policy MAY impose additional approval requirements.

A successful stop leaves the logical server `stopped`; it does not destroy the VM or delete data.

### 3.5 `server.backup`

Captures a consistent backup using the game adapter's declared consistency mode, transfers objects, writes a manifest, and verifies every required object. Immediately before the first backup-related lifecycle transition or adapter dispatch, the core MUST capture and durably persist the target's current lifecycle state as immutable `backup_initial_lifecycle_state` metadata on the operation. This metadata is core-owned, bound to the operation's exact server, environment, and instance target, and MUST remain unchanged through retries and restart. It MUST NOT be accepted from request parameters or adapter output. A target change requires reconciliation.

The core MUST preserve whether `resume_after_backup` was omitted in the immutable request snapshot. Omission defaults to resuming a `ready` server; a `degraded` or `stopped` server remains stopped. Explicit `false` leaves the server stopped. Explicit `true` requests resume from `ready` or `degraded`; a `stopped` server remains stopped. Resuming from `degraded` is permitted only when current policy allows it and fresh readiness checks pass for the exact target. Any resumed runtime MUST receive a new data generation before it can write; the captured pre-backup generation MUST NOT become current again. Every successful backup operation MUST include its captured initial state, and its final lifecycle state MUST match this policy. A failed or unverified backup MUST NOT be recorded as verified.

### 3.6 `server.restore`

Restores the immutable backup identified by `backup_id`. Its manifest `server_id` and `environment_id` MUST match the logical restore target. The physical `target_instance_ref` MAY differ from the source instance when replacing a host. Integrity, environment ownership, data format, and game compatibility MUST pass before data is made available to the game runtime. A successful restore assigns a new target data generation that differs from the source backup generation. Importing data under a different logical server ID requires a separate, explicitly authorized workflow. Replacing existing data requires `replace_existing_data=true` plus explicit approval where policy requires it. Default final state is `stopped`; `start_after_restore` defaults to `false` and when set to `true` triggers startup and validation. `replace_existing_data` defaults to `false`.

### 3.7 `server.destroy`

Destroys only the exact `expected_instance_ref` attached to the logical server. Before transitioning to `destroying`, the controller MUST verify or create a backup for the current known `data_generation_id` using `backup_profile`. The requested `backup_profile` and the verified backup's storage profile MUST both match the logical server's recorded `storage_profile`. A `verified_backup_id` MAY be supplied as a candidate, but the controller MUST independently verify ownership, storage profile, exact generation match, integrity status, and policy. A missing/unknown current generation blocks destruction until a new consistent backup is created.

Production policy SHOULD require a separate approval bound to the exact destroy plan. The controller rechecks target identity, backup verification and storage profile, environment, locks, and approval immediately before provider dispatch. Success means provider absence is confirmed; the logical server remains in `destroyed` state and retains backup references.

### 3.8 `server.recover` (optional)

Recovers an unhealthy or degraded game runtime in place on the exact `expected_instance_ref`. It is opt-in: the controller MUST refuse it at planning for a server without a trusted recovery profile, and MUST refuse it while that server's persisted recovery cooldown is active or its attempt budget for the window is spent. A recovery attempt is spent immediately before the first mutation and at most once per operation, including across controller restarts.

The controller MUST observe the game unhealthy or degraded and the exact unit running a known `runtime_id` before any mutation; a healthy or unknown health result ends the operation without a mutation. It MUST then drain the proxy backend, then request a game save in the same operation, then restart the exact unit on the same instance with `force` false, a bounded grace period, the inspected `expected_runtime_id`, and the recorded save step and its exact confirmation. A failed, rejected or unknown save MUST NOT be followed by a restart, and the backend stays drained. `server.recover` MUST NOT create, replace, reboot or destroy a provider instance and MUST NOT force-stop a runtime.

After the restart, a unit inspection MUST report a `runtime_id` different from the inspected one before readiness is checked. Readiness MUST be bound to that new runtime and observed no earlier than its own dispatch; a listening port, a stale startup line or readiness of the previous runtime does not count. Only then may the backend be re-registered, with a readiness assertion that is current at registration. A failed or unknown readiness leaves the backend drained.

An unknown outcome of a drain, save, restart or registration MUST NOT be replayed. An uncertain restart is reconciled only by inspecting the exact unit; when inspection cannot prove the outcome, the operation needs an operator. Lifecycle states follow `draining`, `stopping`, `stopped`, `starting`, `validating` and `ready`, because the transition table does not allow `stopping` to `starting` directly.

### 3.9 Cancellation boundaries

Cancellation follows [operations.md section 9](operations.md#9-cancellation). The controller applies it only at a step boundary and never interrupts an adapter call. A step is mutating when its capability descriptor declares `mutating: true`. The point of no return is the dispatch of the named step: once that step's dispatch is recorded, a new cancellation request is refused with 409 `core.operation.not_cancellable`, and a cancellation recorded before that dispatch prevents it.

| Operation | Cancellable | Point of no return | Effect when applied |
|---|---|---|---|
| `server.define` | Never | Acceptance | Not applicable. Every request is refused with 409 `core.operation.not_cancellable`. |
| `server.provision` | At every step boundary | None | Before `hosting.instance.create` is dispatched, the server returns to the state it held before the operation. After a confirmed create, the instance reference stays recorded and the server becomes `failed`. |
| `server.start` | At every step boundary | None | Before `execution.unit.start` is dispatched, the server returns to `stopped`. After a confirmed start, the server becomes `failed`. |
| `server.stop` | At every step boundary | None | Before the first drain, save or stop step is dispatched, the server returns to the state it held before the operation (`ready` or `degraded`). After any of them is confirmed, the server becomes `failed`. |
| `server.backup` | At every step boundary | None | Before the first save, stop, capture or object write is dispatched, the server returns to the lifecycle state captured before the backup. After any of them is confirmed, the server becomes `failed`; objects already written stay recorded and are not reported as a verified backup. |
| `server.restore` | Until `game.restore` is dispatched | `game.restore` | Before that dispatch, the server returns to the state it held before the operation, with game data unchanged. |
| `server.destroy` | Until `hosting.instance.destroy` is dispatched | `hosting.instance.destroy` | Before that dispatch, the server returns to the state it held before the operation, and the instance is untouched. A backup this operation verified stays recorded. |
| `server.recover` (optional) | At every step boundary | None | Before the drain is dispatched, the server returns to the state it held before the operation. After a confirmed drain, save or restart, the server becomes `failed`. |

[lifecycle.md section 4.1](lifecycle.md#41-lifecycle-effect-of-cancellation) defines these lifecycle effects. An uncertain outcome of a dispatched step is reconciled before cancellation is applied; while it stays unknown, the operation needs an operator and is not `cancelled`.

## 4. Required postconditions

An operation MUST NOT become `succeeded` until its listed postconditions are confirmed.

| Operation | Required postcondition |
|---|---|
| `server.define` | Logical server exists in `unprovisioned`; no infrastructure side effect occurred. |
| `server.provision` | Instance reference recorded; host preparation, optional restore, runtime start, and readiness all passed; state `ready`. |
| `server.start` | Current runtime is ready and required checks passed; state `ready`. |
| `server.stop` | Runtime is confirmed stopped and save/flush result is recorded; state `stopped`. |
| `server.backup` | Manifest and all required objects pass integrity/ownership checks; final state matches resume policy. |
| `server.restore` | Selected backup is restored and game validation passes; final state is `stopped` or `ready` according to request. |
| `server.destroy` | Exact provider instance absence confirmed; verified backup remains associated with the logical server; state `destroyed`. |
| `server.recover` (optional) | Backend drained before any mutation; same-operation save confirmed; clean in-place restart to a distinct `runtime_id` on the same instance; fresh readiness bound to that runtime; backend re-registered after it; state `ready`. |

## Result schemas

Successful operation results use the canonical envelope from [operation-result.schema.json](schemas/operations/operation-result.schema.json). The current typed payload schemas are:

| Operation | Result schema |
|---|---|
| `server.define` | [server-define-result.schema.json](schemas/operations/server-define-result.schema.json) |
| `server.provision` | [server-provision-result.schema.json](schemas/operations/server-provision-result.schema.json) |
| `server.start` | [server-start-result.schema.json](schemas/operations/server-start-result.schema.json) |
| `server.stop` | [server-stop-result.schema.json](schemas/operations/server-stop-result.schema.json) |
| `server.backup` | [server-backup-result.schema.json](schemas/operations/server-backup-result.schema.json) |
| `server.restore` | [server-restore-result.schema.json](schemas/operations/server-restore-result.schema.json) |
| `server.destroy` | [server-destroy-result.schema.json](schemas/operations/server-destroy-result.schema.json) |
| `server.recover` (optional) | [server-recover-result.schema.json](schemas/operations/server-recover-result.schema.json) |

Every standard operation now has a registered typed result schema; the conformance suite checks the operation type and exact target binding.

## 5. Input schemas

Schemas are published under [schemas/operations](schemas/operations/). Provisioning uses [hosting/provision-request.schema.json](schemas/hosting/provision-request.schema.json). The schema registry is [schemas/index.json](schemas/index.json).

## 6. Extending the operation catalog

A new standard operation requires:
1. A stable namespaced operation type.
2. Exact input and output schemas.
3. Authorization and approval requirements.
4. Preconditions, state transitions, and postconditions.
5. Idempotency, cancellation, timeout, and reconciliation rules.
6. Positive and negative conformance vectors.
7. Documentation of compatibility and versioning.

A private extension MAY use a reverse-domain namespaced operation type, but MUST NOT use the `server.*` namespace reserved for standard operations.
