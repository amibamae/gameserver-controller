# Operator Quick Reference: Start, Stop, Save, and Drain

This page is the fast reference for the everyday operations a server operator
runs against the controller: starting a server, stopping it, saving game data,
and draining a backend from the proxy. It describes **what the operator does,
how it flows through the system, and where each piece lives**. It is a
reference for the operator; the authoritative rules are the linked protocol
contracts, and this page must never contradict them.

Read this alongside:

- [Standard operation catalog](../protocol/operation-catalog.md) — the exact
  operation types, parameters, and postconditions.
- [Durable operation model](../protocol/operations.md) — how an accepted
  request becomes a durable, retryable operation.
- [Management API overview](../protocol/management-api/overview.md) — the
  routes an operator (or an operator-facing client) calls.
- [Proxy bridge API](PROXY_BRIDGE_API.md) — the Velocity-side routes,
  including `drain`.

## 1. Where the operations live (read this first)

Start, stop, save, and drain do **not** all live in one place. They route
through different parts of the system. Confusing these is the most common
operator mistake.

| Operator action | Standard operation | Handled by | Velocity plugin route? |
|---|---|---|---|
| Start the server | `server.start` | Execution adapter | No |
| Stop the server | `server.stop` | Execution adapter + game adapter (save) | No |
| Save game data | *(part of `server.stop`)* or `server.backup` | Game adapter | No |
| Drain the backend | Manual; not yet part of `server.stop` | Proxy bridge | **Yes** |

Key points:

- **There is no standalone `save` standard operation.** A save/flush is
  performed as a step inside `server.stop` (the game-native save request) and
  again as the consistency capture inside `server.backup`. An operator never
  calls a bare `save` route.
- **`server.stop` is the one operation that does several things at once.**
  It requests the game-native save/flush, gracefully stops the execution unit,
  and confirms termination. It does not drain the proxy yet (section 4).
- **The Velocity plugin only exposes proxy-bridge routes.** It implements
  registration, drain, session inspection, and session transfer for the proxy.
  It does **not** implement start, stop, or save. If you are looking for a
  `POST /v1/.../start` style route on the plugin, it does not exist and never
  will — start/stop/save are controller operations routed to the execution and
  game adapters.

## 2. How the operator invokes an operation

Every one of these operations is requested as a **durable operation** through
the management API, not as a direct adapter call:

```
POST /v1/servers/{server_id}/operations
```

with the operation type and its type-specific parameters in the body, plus a
required `Idempotency-Key` header. The controller validates the parameters,
checks authorization and environment scope, acquires the per-server lock, and
persists the durable operation **before** any external side effect. The
operator then reads the outcome with:

```
GET /v1/operations/{operation_id}
```

Polling the operation resource is authoritative; the optional
`GET /v1/operations/{operation_id}/events` stream is informational.

What the operator actually needs to know for each operation is the **type**
and the **parameters**. Everything else (persistence, lock, retry,
reconciliation, audit) is handled by the controller.

> Note on current wiring: the start/stop workflows are implemented and
> fake-adapter-tested, and the management runtime currently serves operation
> inspection. The remaining management routes (including the submit route for
> every operation) and the live adapter wiring are tracked in the
> [roadmap](ROADMAP.md). The operation *names* and *semantics* below are the
> protocol contract and will not change.

## 3. Start — `server.start`

**What it does:** starts the current recorded execution unit on the current
recorded instance and validates that the game is ready.

- **Handled by:** the execution adapter (the unit-management step is
  `execution.unit.start`), then the game adapter's readiness checks.
- **Prerequisite:** the logical server exists and has a recorded instance and
  execution unit (i.e. it was defined and provisioned, or restored). Starting
  an `unprovisioned` server fails.
- **Postcondition (must hold before the operation is `succeeded`):** the
  current runtime is ready and the required checks passed; server state is
  `ready`.
- **Idempotent start:** a repeated start request may return success without
  starting a duplicate process when inspection confirms the runtime is already
  ready.

Operator flow: submit `server.start` for the server, then poll the operation
until it reaches a terminal status.

## 4. Stop — `server.stop`

**What it does:** requests the game-native save/flush, gracefully stops the
execution unit, and confirms termination.

- **Handled by:** game adapter (save/flush,
  `game.save.request`) → execution adapter (graceful stop,
  `execution.unit.graceful_stop`).
- **Default parameters:** `drain=true` and `force=false` when omitted. Force
  stop is **not** the default; when supported it needs a separate capability,
  permission, an explicit `force=true`, and a valid `approval_id` (the schema
  rejects `force=true` without an approval reference).
- **Servers behind a proxy:** the proxy drain is not integrated yet, so the
  controller refuses a stop that asks for one, which is the default. Drain the
  backend at the proxy first (section 6), then send `drain=false`. `server.start` does
  not register the backend again, so register it at the proxy afterwards.
- **Prerequisite:** the server is `ready` or `degraded`, its instance is active
  and its execution unit is running. Otherwise the stop fails before the save.
- **A `degraded` server:** if its game is unhealthy, prefer `server.recover`
  where it is enabled. Once a stop has asked for the save, a rejected save
  leaves the server `failed`, which only `server.restore` and `server.destroy`
  accept. A server with `recover` enabled cannot use either one, so no operation
  accepts it then. The game keeps running after a rejected save. A save with no
  clear answer needs an operator.
- **Interrupted before the save:** if the controller stops or crashes while a
  check before the save is unanswered, it repeats that check after it restarts,
  unless `controller.defaults.retry_limit` is used up (a limit of 0 allows no
  repeat). At the limit, a normal controller stop fails the operation: nothing
  was saved or stopped, a `ready` server becomes `degraded`, and you can send
  `server.stop` again. A crash at the limit, or an adapter that answers the
  last check with `accepted` or `outcome_unknown`, moves the stop to
  `needs_operator`. The server then stays locked although nothing was changed,
  and a held stop cannot be resumed.
- **A check that times out or returns an error** while the controller is running
  fails the stop without a repeat. Nothing was saved or stopped, and a `ready`
  server becomes `degraded`.
- **Postcondition (must hold before `succeeded`):** the runtime is confirmed
  stopped and the save/flush result is recorded; server state is `stopped`.
- **It does not destroy anything.** A successful stop leaves the server
  `stopped`; it does not destroy the VM or delete data.

Operator flow: submit `server.stop` (the defaults suit a server that is
not behind a proxy),
then poll the operation. If you intentionally want a hard stop, that requires
the force path and approval — treat it as an incident action, not a routine
one.

**This is the operation that saves for you.** Most operators do
not need to trigger the save separately. The drain step is not integrated yet;
see above for servers behind a proxy.

## 5. Save — there is no standalone save

**Save is not a top-level standard operation.** It happens as a step inside
other operations:

- **Inside `server.stop`:** the game-native save/flush
  (`game.save.request`) runs before the execution unit is stopped. Use a
  normal stop when the goal is "save and shut down cleanly."
- **Inside `server.backup`:** a backup captures a *consistent* snapshot using
  the game adapter's declared consistency mode, which for a live game means
  quiescing/preparing the data so the capture is safe. Use `server.backup`
  when the goal is "persist a restorable copy without stopping the server."

So: if you tell yourself "I want to save," decide *why*:

- **Save and stop the server** → run `server.stop` (it saves, then stops).
- **Save as a restorable backup without stopping** → run `server.backup`.
- **Just flush the game's in-memory data and keep playing** → there is no
  standalone operation for that today; the controller's save step is always
  paired with a stop or a backup capture. Do not assume a bare save route
  exists.

## 6. Drain — the proxy bridge route

**Drain** stops new players being routed to a backend while leaving connected
players in place. It is the only one of these actions with a direct
operator-facing route, and it lives on the **proxy bridge**, not on the
controller's operation catalog.

Two ways an operator drains:

1. **Implicitly, through `server.stop`.** Not integrated yet: the controller
   refuses a stop that asks for a drain on a server behind a proxy.
2. **Directly, against the proxy bridge**, when you want to drain a backend
   without stopping the server (e.g. maintenance that should stop new players
   but keep the world running):

   ```
   POST /v1/backends/{backend_id}/drain
   ```

   This replies `200` with the backend state (`draining`, not routable). A
   backend that is not registered replies `404 backend_not_found`.

After a drain, confirm the backend state and that no new sessions are arriving:

```
GET /v1/backends/{backend_id}
```

`registration` will read `draining`. Connected sessions keep working; new ones
go to the fallback. To stop the server after a manual drain, run `server.stop`
with `drain=false`.

The full set of proxy-bridge routes (`GET/PUT/DELETE /v1/backends/...`,
`POST .../drain`, session inspect/transfer, `GET /v1/info`) is in the
[proxy bridge API](PROXY_BRIDGE_API.md).

## 7. Operator cheat sheet

| I want to... | Do this | Type / route | Ends with |
|---|---|---|---|
| Start the server | Submit the start operation | `server.start` | state `ready` |
| Stop and save the server (normal) | Submit the stop operation (defaults; behind a proxy, drain first and send `drain=false`) | `server.stop` | state `stopped`, save recorded |
| Hard-stop with approval | Submit stop with `force=true` + `approval_id` | `server.stop` | state `stopped` |
| Persist a restorable copy without stopping | Submit the backup operation | `server.backup` | verified backup, per resume policy |
| Stop new players, keep the world running | Hit the proxy bridge drain route | `POST /v1/backends/{backend_id}/drain` | backend `draining` |
| Check any operation's outcome | Poll the operation | `GET /v1/operations/{operation_id}` | terminal status |

## 8. Restore: the unit check

A restore replaces the world. A game process that ran during the write still
holds the old world and saves it when it stops. So every `server.restore`
inspects the execution unit right after the write. This also applies when
`start_after_restore` is `false`. The unit must be seen stopped or absent, and
the controller must record that within 60 seconds after the write finished.

If the check does not pass, the restore fails, no start is sent, and the server
is `failed` and unlocked:

| Error code | Meaning | What to do |
|---|---|---|
| `core.restore.runtime_not_stopped` | The unit was not seen stopped after the write. The data is unknown. | Stop the unit on its host. `server.stop` does not accept a `failed` server. Then restore again. If the unit was already stopped, check the clocks of the controller and the host: a clock that was set back can cause this. |
| `core.restore.runtime_check_late` | The unit was seen stopped, but not within 60 seconds. The usual cause is that the controller was down. An inspection that takes that long has the same result. The data is unknown. | Restore again. |
| `core.restore.runtime_unit_changed` | The configuration names another unit than the restore planned to start. The restored data was verified. | Correct the configured unit if it is wrong. Then restore again. |

Each new restore needs a new approval, because the first restore used its own.
It writes nothing until the unit is seen stopped.

- **What the check does not show:** a process that saves its old world and stops
  before the check is not noticed. Do not start or stop the unit by hand while a
  restore runs.
- **Restores from before this check:** a restore that was accepted by an older
  controller has no unit check. A crash during a step after its write moves it to
  `needs_operator`, as before. If the controller was down between two steps
  instead, the restore continues and can succeed although an old process saved
  its world meanwhile. Check the world yourself after such an outage.
- **Before a rollback:** let running restores finish before you install an older
  controller. It does not know the check, moves such a restore to
  `needs_operator` and keeps the server locked. A held restore cannot be resumed.

## 9. Cross-references

- Operation types, parameters, and postconditions:
  [operation catalog](../protocol/operation-catalog.md).
- Execution capabilities (`execution.unit.start`, `execution.unit.graceful_stop`):
  [execution adapter contract](../protocol/adapters/execution.md).
- Game capabilities (`game.save.request`, readiness, backup prepare/capture):
  [game adapter contract](../protocol/adapters/games.md).
- Proxy bridge routes, including `drain`:
  [proxy bridge API](PROXY_BRIDGE_API.md).
- Durable operation acceptance, retry, cancellation, reconciliation:
  [operations protocol](../protocol/operations.md).
- Management API routes and idempotency:
  [management API overview](../protocol/management-api/overview.md).
