# Durable workflow engine

`internal/workflow` advances an accepted operation through its persisted steps
and the versioned in-process adapter registry. It is a reusable Phase 2
component; the CLI does not expose it yet. The metadata-only `server.define`
and fake-adapter `server.start` and graceful `server.stop` workflows are
implemented. Other standard lifecycle definitions are still to be wired.

## `server.start`

At acceptance, a trusted `ServerStartProfileResolver` selects the game release,
execution unit, readiness set, and exact check versions for the stored logical
server. The workflow verifies that the selected check set is declared by the
game adapter and persists a four-step plan: inspect the exact provider
instance, start the exact execution unit, inspect that unit, and evaluate the
versioned game readiness checks. Adapter IDs, capability versions, resource
references, and readiness requirements are immutable before dispatch.

The workflow starts only a stopped logical server whose managed provider
instance and optional `expected_instance_ref` still match. It dispatches the
runtime start only after the provider reports `active`. If a start result is
ambiguous, the workflow invokes the read-only unit inspection capability pinned
in its plan. It retries only after inspection confirms `absent` or `stopped`;
`starting` remains pending and unclear states require operator review. A
provider or runtime inspection that definitively blocks the next step fails the
operation without issuing that step.

The lifecycle is projected through `starting` and `validating`. The operation
becomes `succeeded` and the logical server becomes `ready` atomically only
after the runtime is confirmed running, every exact versioned readiness check
passes, and the controller can create a fresh readiness assertion. A failed
readiness postcondition produces a failed operation and a `degraded` server.
The workflow is exercised exclusively with scripted fake adapters; it does
not connect to Vultr, a game server, or an execution host.

## `server.stop`

At acceptance, a trusted `ServerStopProfileResolver` selects the exact game
release and execution unit for the stored logical server. The workflow pins a
provider inspection, runtime inspection, game-native `game.save.request`, and
`execution.unit.graceful_stop` before dispatch. A successful result requires a
confirmed save bound to the exact server, environment, release, and instance,
plus a stopped result for the exact execution unit. The lifecycle moves through
`stopping` and reaches `stopped` only with the typed result committed.

An unknown game-save result stays `needs_operator` because the protocol has no
read-only save-status capability. An ambiguous graceful stop is reconciled by
inspecting the exact unit; it is retried only when that inspection confirms the
unit is still running. An inspection that a controller stop or crash cut
short, or that was answered `accepted` or `outcome_unknown`, is repeated within
the attempt limit, and the server keeps its state meanwhile. A timeout or adapter
error while the controller is running fails the stop without a repeat, and a
`ready` server becomes `degraded`. An inspection that already succeeded is not
repeated, and the save and the stop are never repeated this way.
Force-stop requests are rejected until exact-target approval validation is
wired. Proxy drain is also incomplete: a configured
network profile with the default drain request fails planning rather than
stopping without a confirmed drain. The fake tests contact no proxy, server,
or provider.

## Dispatch and recovery

Before dispatch, the engine checks that the operation's exact protocol version,
adapter, capability version, input schema, and output schema are available. A
step is durably marked `running` and its attempt number is advanced before the
adapter is called. A completed response is schema-validated and its output is
stored with the step. An accepted response moves the operation to `waiting`;
the external operation reference is retained. A timeout, malformed response,
or other possibly-effectful failure moves the step to `outcome_unknown` and the
operation to `reconciling`.

An operation-specific `Definition` supplies preconditions, reconciliation,
and typed success and partial-failure result construction. The engine never
infers that an ambiguous action is safe to repeat. A definition may return
`safe_to_retry` only after it has established that repeating that exact step is
safe. The engine rechecks preconditions and enforces a bounded attempt count
before retrying.

`Recover` marks a step that remained `running` at process shutdown as
`outcome_unknown`; it does not contact adapters. A caller can then schedule the
operation for reconciliation. `Resume` requires an injected authorizer for the
exact persisted operation and resumes through reconciliation, never by
directly replaying an uncertain action.

The controller's authorizer, `RecordedResumeAuthorizer`, accepts only a held
`server.provision` for which an operator recorded a decision about that exact
hold. `controller-setup recovery` records it while the controller is stopped,
and `StartRunner` applies it before the first scan. A decision may name the
execution that an interrupted bootstrap delivery or restore started. Provision
reconciliation then inspects that execution, and completes the step only if
the inspection matches the recorded target and input. A name that is not
confirmed is never written to the step. [Recovering a held
provision](HELD_PROVISION_RECOVERY.md) lists each hold and its safe exit.

A read-only call that fails because the controller is stopping normally fails
its step. A definition that implements `InterruptedReadRetrier` can keep the
step instead: the engine writes nothing, so the step stays `running` as after a
crash, and the next run reconciles it. `server.provision` keeps its read-only
steps once the provider create has succeeded and repeats them on restart, so a
stop while the new VM boots does not leave the VM in a failed operation. Each
repeat uses one step attempt, so with `retry_limit: 0`, or after more stops
than the limit allows, the operation instead suspends for an operator with
`core.operation.retry_limit`, still holding the VM. `server.recover` keeps its
checks after the restart in the same way. `server.backup` and `server.restore`
keep their read-only steps and `server.stop` its two inspections, but all three
also implement `InterruptedLastReadFailer`: a normal controller stop during the
last allowed attempt fails the operation, which releases the server. A crash
during that attempt still suspends it for an operator. A restore that fails this
way after its write leaves the server `failed` with unknown data. A stored
restore plan without the unit check after the write repeats nothing after that
write. A mutating call is never kept this way.

A panic in an adapter call or an operation run is contained to that operation;
other operations keep running. A panicking adapter call is an ordinary failed
call: a mutating step becomes `outcome_unknown` and is reconciled, and a
read-only step fails. A panic in workflow code leaves the stored operation as a
crash would, so the next scan continues it: a step that was already claimed is
reconciled before anything is repeated. After three panics in total the
controller stops running that operation until it restarts. The operation keeps
its last state, such as `running`, and its locks, so look for
`stopped_until_restart` in the controller log. For these panics the log gets
the type and stack but not the value, which can contain a credential.

The current bbolt deployment supports one controller process per database
file. The engine has an in-process dispatcher guard and the store uses
revision-checked updates; there is no distributed worker lease. Multiple
controllers or remote workers need a different transactional locking design.

When every step has succeeded, the engine checks the operation's postconditions
and builds its typed result. An unmet postcondition fails the operation with
`core.workflow.postcondition_unmet`, and an unusable result suspends it with
`core.workflow.result_invalid`. A check that proves nothing does neither. This
applies when the run ended, or when the error shows a damaged store record, a
lookup that timed out, or a file that could not be accessed. The operation then
stays `running`, and the next run repeats the check without calling an adapter.
Suspending instead would strand the operation, because an operation without an
unfinished step cannot be resumed.

This hold has no time limit of its own, although a readiness result can expire
meanwhile and fail the operation. It ignores the operation's deadline and keeps
the server lock, and the API shows only `running`. The one sign of it is the runner's
`operation run finished` log line with the error, repeated after each 5-second
scan.

A damaged operation record affects every server. The scan fails on the first one
and queues nothing, which is logged as `durable operation scan failed`, and the
controller refuses to open the store at its next start. Unfinished operations
are not picked up again until the store is repaired.

Some read failures still count as an unmet postcondition, because the engine
cannot recognise them:

- `server.backup`: the stream broker reports an error reading a staged stream
  record or its bytes without the cause.
- `server.provision` and `server.restore`: any profile error is reported without
  the cause.

A record or file that is absent, and a readiness result that has expired by the
next run, are also unmet postconditions.

## Limits

This package includes a generic durable `server.destroy` workflow with fake-
adapter tests. The workflow requires trusted profile, verified-backup, and
authorization resolvers, but has no production hosting adapter or `gsc-pilot`
CLI command wired to it. The standard `server.provision`, `server.backup`, and
`server.restore` workflow definitions and a controller API/worker remain future
work. Cancellation handling, process or remote adapter transports, runtime
configuration, credential-accessor integration, and provider adapters remain
separate work. A bounded systemd credential accessor exists in
`internal/credential`, but the workflow engine does not call it. Tests use only
scripted fake adapters and a local temporary bbolt database; they do not contact
a provider or server.

The workflow package can build a short-lived readiness assertion from a
persisted, successful `game.readiness.check` step and a trusted, versioned
readiness check set. It binds the assertion to the operation, logical server,
managed instance, release, and exact check versions, and uses the earliest
expiry among the individual checks. `server.start` validates and returns this
assertion before its atomic transition to `ready`; other workflows do not yet
consume it for restore or provision postconditions.

The store now creates a durable logical-server record in the same bbolt
transaction that accepts `server.define`. That record starts as
`unprovisioned`, keeps the selected profile references and original validated
definition, and is keyed by environment and server ID. Definition requests
cannot contain adapter steps, secret references, or an external instance
reference. The store also supports an atomic operation/server-state commit.
Each committed lifecycle transition records the authenticated actor, operation,
previous and next state, cause, request fingerprint, timestamp, and completed
step IDs that provide evidence. The engine routes definitions that implement
the pure lifecycle projector through this transaction. Definition, start, and
graceful-stop workflows use this transaction to update server state alongside
their durable progress and typed results.

Operation acceptance also requires an injected trusted planner. A request
cannot supply adapter steps. The injected authorizer must check actor access
to the operation and target before planning can inspect server state, then
authorize the exact resolved plan before persistence. Definition, start, and
graceful-stop planners are covered. Provision, backup, restore, and destroy
plans remain incomplete. Stop planning rejects `drain_timeout_ms` until proxy
drain is integrated, including when the caller disables drain. The store rejects every accepted
`server.*` lifecycle operation except `server.define` unless its target already
has a valid durable logical-server record; a rejected request cannot leave an
operation or lock behind.

`SchemaRequestValidator` checks the standard operation request against the
compiled protocol schemas, binds `server.define` and `server.provision` targets
to their parameters, and validates separate secret-reference metadata. The
acceptance package exposes this validator, but there is not yet a production
controller/API composition that wires it into a running service.

Before the first `server.backup` lifecycle transition or adapter dispatch, the
engine calls `CaptureBackupInitialState`. The bbolt transaction captures the
current ready, degraded, or stopped state while checking the operation revision,
its durable server lock, and the exact managed instance. Requests cannot supply
this metadata, and ordinary operation updates cannot change it. If capture
fails while the operation is pending, it stays pending and no adapter is
dispatched. If recovery finds an already active operation without the snapshot,
the engine suspends it. Backup lifecycle transitions require the saved context.
This boundary does not implement the backup plan, scheduler, or retention
cleanup.
