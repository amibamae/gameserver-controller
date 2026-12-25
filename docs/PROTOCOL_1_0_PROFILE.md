# Protocol 1.0.0 reference profile statement

**Status:** draft for the 1.0.0 release candidate. This is the profile statement that [PROTOCOL_STABILIZATION.md](PROTOCOL_STABILIZATION.md) ("Document which requirements apply to each profile and which optional capabilities are not claimed") and [CONFORMANCE_EVIDENCE.md](CONFORMANCE_EVIDENCE.md) (`n/a` rows) refer to. Verify every pin below again on the exact candidate commit.

It adds no protocol behaviour. Each limit below is something the protocol already allows. Each unsupported feature is refused explicitly and pinned to a test of that refusal.

## Claimed profile

- **Conformance target:** controller core ([requirements section 2](../protocol/conformance/requirements.md#2-conformance-targets)).
- **Implementation:** the reference controller in this repository (`cmd/controller`), run with scripted adapters and its durable bbolt store.
- **Operations:** the seven standard operations, `server.define`, `server.provision`, `server.start`, `server.stop`, `server.backup`, `server.restore` and `server.destroy`, as scoped by [ROADMAP.md](ROADMAP.md) "Protocol 1.0.0 reference scope" (#594, `4eb9101aaf`).
- **Management API:** HTTPS with API-key bearer authentication.

The profile claims only what CONFORMANCE_EVIDENCE.md shows as tested on the candidate commit.

## Not claimed: rejected and pinned

The owner scoped these out of 1.0.0 in #594. Each one is refused explicitly, never silently omitted.

| Feature | Requirement rows | What the controller does | Protocol basis | Pinned by |
|---|---|---|---|---|
| Operation cancellation | L74 (cancellation path) | `POST /v1/operations/{id}/cancel` answers 501 `core.api.not_implemented`; 401 without valid credentials. | [overview section 3](../protocol/management-api/overview.md#3-initial-endpoints): "A controller that does not yet support cancellation or the event stream returns 501". Requirements line 74 states the 501 answer for a controller without cancellation. [Operations section 9](../protocol/operations.md#9-cancellation) says 1.0.0 defines no cancellation behavior for any operation type. | `internal/managementapi/servers_test.go:TestCapabilitiesAndUnimplementedRoutes` |
| Operation event stream | L59 | `GET /v1/operations/{id}/events` answers 501 `core.api.not_implemented`; 401 without valid credentials. Clients poll the operation resource. | Overview section 3 (the stream is optional); [operations section 18](../protocol/operations.md#18-resolved-policy-decisions): the controller "MAY expose an event stream". | Same test |
| Standalone restart (`execution.unit.restart`) and optional `server.recover` | L64 | Not claimed. Unless the operator opts a server in with a [`recover` block](CONFIGURATION.md#reference-recovery), no operation dispatches `execution.unit.restart` for it, and a valid `server.recover` request is refused before anything is recorded or any adapter is called. Over HTTP the refusal is 422 `core.operation.unsupported_type`. | Overview section 3: an operation type the controller cannot run to completion is refused with 422 `core.operation.unsupported_type`. `server.recover` is optional (#533). | `internal/controllerruntime/runtime_reference_profile_test.go:TestReferenceControllerDoesNotOfferStandaloneRestart`; `internal/managementapi/submit_expiry_test.go` ("unsupported workflow" case: the HTTP 422 mapping) |

L74's safety clauses still apply: cancellation never implies rollback, and an uncertain dispatched call is never reported `cancelled` or retried before reconciliation. The controller sets neither `cancellation_requested` nor `cancelled`.

Rows L59, L64 and L74 are `n/a` for this profile on the owner's decision in #594. The post-1.0 cancellation design is parked on branch `claude/post-1.0-cancellation-protocol` (`docs/POST_1_0_CANCELLATION.md` there). It is not part of 1.0.0.

## Not applicable: signed off by the owner

The owner signed these rows off as not applicable to the 1.0.0 reference profile on 2026-12-10.

| Row | Requirement | Reason |
|---|---|---|
| L92 | Game migration | `game.migrate` is optional and conformance is per advertised capability (`protocol/adapters/games.md:29`, `protocol/adapters/README.md:80`). No operation or workflow invokes it. |
| L146 | Client treats unknown status values safely | Management-client profile, not controller core. This repository ships no management client. |
| L147 | Client never assumes a request timeout means failure | Same as L146. |
| L150 | Local authentication by operating-system peer identity | The local-socket profile is optional (`protocol/management-api/authentication.md:13`). The controller serves only TLS over TCP with bearer authentication; loopback TCP still needs a token. |

**Owner sign-off:** given 2026-12-10 for L92, L146, L147 and L150.

## Scope decisions for 1.0.0

The owner made these decisions on 2026-12-10. They add no protocol behaviour.

- **Destroy is final for the 1.0.0 reference runtime.** It refuses to provision a destroyed logical server and does not offer provision-time restore. Independent implementations that support replacement still follow the replacement requirements in [the lifecycle contract](../protocol/lifecycle.md#57-replacement). The [conformance evidence map](CONFORMANCE_EVIDENCE.md) records the owner decision and the running-controller refusal test, `TestReferenceControllerRefusesToReprovisionADestroyedServer`.

- **Game-adapter duties: L93 (configure digest) and L140 (restore archive-path safety).** The controller core does not claim them. They are duties of a game adapter that advertises `game.configure` or performs restore extraction. Main ships no real game adapter, and no non-test code dispatches `game.configure`. An adapter that claims these capabilities must pass L93 and L140 itself.
- **Installation validation (part of L95).** `game.validate_installation` is not a separate step of any 1.0.0 operation, and no non-test code dispatches it. The controller relies on the install result instead: an `installed` or `already_installed` result must carry exactly one `verified` result per pinned artifact, with the pinned checksum as both expected and observed (`internal/workflow/server_provision_release_pins.go`). A contradictory or unknown install result stops the operation for an operator without retry (`internal/controllerruntime/runtime_reference_install_test.go:TestReferenceControllerRejectsContradictoryAlreadyInstalled`). L95 stays partial for the validation and configuration clauses.
- **Capability discovery.** It is unchanged for 1.0.0. `GET /v1/capabilities` lists adapter descriptors only. A client learns that cancellation, events or `server.recover` are unsupported from the 501 or 422 answer, as overview section 3 defines.
