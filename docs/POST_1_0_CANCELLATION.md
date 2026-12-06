# Post-1.0 operation cancellation (L74)

**Status:** parked work for after Protocol 1.0.0. It is not part of the 1.0 release scope. [ROADMAP.md](ROADMAP.md) "Protocol 1.0.0 reference scope" (#594) defers cancellation, event streaming and standalone restart. The 1.0 reference controller keeps its tested 501 `core.api.not_implemented` answer for `POST /v1/operations/{id}/cancel`. Do not merge this branch into main before the owner reopens cancellation work.

## What this branch contains

Protocol rules only. No runtime code calls them, and the controller still answers 501.

| Area | Change |
|---|---|
| `protocol/lifecycle.md` | Seven cancellation transitions: `provisioning` to `unprovisioned` or `destroyed`; `starting` to `stopped`; `draining` to `degraded`; `stopping` to `ready` or `degraded`; `destroying` to `stopped`. New section 4.1 gives the lifecycle effect of an applied cancellation. |
| `protocol/operation-catalog.md` | Section 3.9: the cancellation boundary and point of no return for each standard operation, plus optional `server.recover`. |
| `protocol/management-api/authorization.md` | Section 2.2: the cancel decision order. |
| `protocol/management-api/openapi.yaml` | Cancel route responses: 202 (request recorded, or a repeat), 401, 403, 404, 409 `core.operation.not_cancellable`, and 501. |
| `protocol/rpc/errors.md` | Registers `core.operation.not_cancellable` (category `conflict`). |
| `internal/protocolstate/transition.go` | The same seven transitions in the shared Go table, with its exact-set test. |
| `internal/store/bolt_test.go` | The illegal-transition example moves from `provisioning` to `destroyed` (now legal) to `provisioning` to `ready`. |
| `protocol/conformance/test-vectors/` | `management-operations-cancel-decision.json` (22 cases) and `operations-cancellation-lifecycle-effect.json` (15 cases). |
| `cmd/protocol-check/` | Reference evaluators for both vectors, with tests that pin every fixture error message. |
| `protocol/conformance/requirements.md` | Line 74 is extended in place, so no requirement line number moves. The vector index lists the cancellation vectors. |

Evidence when parked: `go run ./cmd/protocol-check` passed 195 fixtures; `go test ./cmd/protocol-check ./internal/protocolstate ./internal/store` passed; `complexity-check -base origin/main` exited 0. Removing a new Go transition makes the lifecycle-effect vector fail.

## Approved design

The owner approved this design on 2026-12-06 and later deferred it past 1.0.

1. Cancellation applies only at a step boundary and never interrupts an adapter call. A dispatched step without a definitive answer is reconciled first. While its outcome stays unknown, the operation needs an operator and is not `cancelled`.
2. A cancel request needs the operation type's own permission (for example `server.provision`) on the same server and environment. There is no `operation.cancel` permission.
3. The controller durably records `cancellation_requested_at` before it acknowledges a request. A `pending`, `running` or `waiting` operation becomes `cancellation_requested`; a `reconciling` one stays `reconciling` with the request recorded.
4. An authorized repeat of an accepted request returns the recorded status or outcome and writes nothing. A new request gets 409 `core.operation.not_cancellable` when the operation is terminal, `needs_operator`, a `server.define`, or past its point of no return. `server.restore` passes it when `game.restore` is dispatched; `server.destroy` when `hosting.instance.destroy` is dispatched.
5. Lifecycle effect: if no mutating step was dispatched, the server returns to the state it held before the operation. If a mutating step was confirmed, the server becomes `failed`, effects stay visible, and nothing is rolled back. If no step remains and postconditions are confirmed, the operation succeeds.
6. A 202 acknowledges the request; only `cancelled` reports completion.

## Outstanding protocol work

These files were reserved by another owner while this branch was written. The prepared text follows.

**`protocol/operations.md` section 9.** Replace the "cancellable wait ... MAY stop polling" bullet with:

> A step in `running` or `waiting` has been dispatched. The controller lets it reach a definitive outcome, or reconciles it, before applying cancellation, and MUST NOT interrupt an adapter call.

Replace "The protocol MUST define cancellation behavior and any point of no return for each operation type." with a pointer to operation-catalog.md section 3.9 and lifecycle.md section 4.1. Then add seven numbered rules for a controller that supports cancellation: request, durable intent, acknowledgement is not completion, boundary serialization, applying, uncertain outcome, and no rollback. Their content is items 1 to 6 above, plus: record `cancelled` with `completed_at`, mark undispatched steps `cancelled`, keep completed steps, and release locks only when no uncertain effect remains.

**`protocol/schemas/operations/operation.schema.json`.** Add an optional `cancellation_requested_at` property (`string`, `date-time`, set once and never changed). Add a conditional that requires it when `status` is `cancellation_requested`.

**`protocol/conformance/package-manifest.json`.** Regenerate it with `go run ./cmd/protocol-check --manifest` after the two edits above.

## Outstanding runtime work (the later PR 2)

- Replace the 501 with the route. Record `cancellation_requested_at` in the same store transaction that checks the operation's revision, so recording a request is serialized against the claim of the next step (`internal/workflow/engine_advance.go` `claimAndDispatch`).
- Teach the engine a cancellation stage in `advanceLocked`: cancel undispatched steps at a boundary, reconcile first, and finish as `succeeded` when nothing remains.
- Track the lifecycle state before the operation for every operation type, not just backup (`BackupInitialLifecycleState`), so the server can return to it.
- Extend every lifecycle projector to handle a cancelled operation.
- Tests: authorization and server scope, duplicate requests, cancel racing dispatch, restart after acceptance, lost adapter replies, harmless early cancellation, confirmed partial effects, and a running-controller test.

## Known risks

- **The new lifecycle transitions are legal for every operation.** The Go table does not know why a transition happens. The runtime must allow the cancellation transitions only when it applies a cancellation; otherwise a workflow bug could, for example, move `provisioning` to `destroyed` and the store would accept it. This branch already had to change one store test that used `provisioning` to `destroyed` as its illegal example. Consider a cancellation-only transition table checked by the store.
- **The stricter waiting rule changes existing text.** It replaces a MAY in operations.md section 9; check that no adapter relies on abandoning a wait.
- **The lifecycle-effect vector models outcomes, not engine timing.** Race and restart behaviour need runtime tests.
- **requirements.md line numbers are evidence IDs.** Extend existing lines in place rather than inserting lines into section 4.
