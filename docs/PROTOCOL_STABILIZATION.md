# Protocol 1.0 stabilization

**Status:** Release-readiness assessment, not a stable release or certification.
The current wire version remains `0.21.0-draft`. This document records gaps and
acceptance evidence; it does not add product features or relax existing gates.

## Reviewed baseline

Source commit: `737e8b6f77c82b4951857de2790d659720befee4`.
At that commit, the [package manifest](../protocol/conformance/package-manifest.json)
reported 166 schemas and 185 fixtures, with these digests:

- Schema registry: `sha256:4016be0077ddc37e2e54311a5b5b4e6970428aaff1966f2c66caffa59f0b45a9`
- Fixture suite: `sha256:1431b40cb1e18b0ca74059303843e346a582886b7ff564a787a5f55ea9f46e43`

The [Go validation run](https://github.com/amibamae/gameserver-controller/actions/runs/46047273050)
reported success on that commit. The
[Velocity plugin run](https://github.com/amibamae/gameserver-controller/actions/runs/46047272994)
reported failure. No new local execution is claimed by this assessment.
Recheck the exact release candidate rather than relying on this historical run.
Later merges have partly superseded this baseline: the manifest now differs,
and the Velocity plugin run passes again. Recheck every row of the checklist
below at the release candidate; the findings record the baseline, not the
current state.
The manifest covers the indexed schemas and JSON fixtures, not the entire
normative package; retain the exact source commit or immutable release tag.

## What stable means

Protocol 1.0 freezes the reviewed observable contract and establishes the
[compatibility policy](../protocol/COMPATIBILITY.md). It does not assert that
every optional capability is implemented, certify security, or authorize
production deployment. Follow the existing Phase 2 implementation gate in
[the release process](RELEASING.md): a minimal Go controller passes the
published behavioral suite with scripted fake adapters, no live infrastructure
and no production credentials. A second-language implementation, Proxmox,
live cloud deployment and advanced availability are not prerequisites.

A capability or operation that is not supported must be explicitly rejected;
unsupported required behavior cannot be silently omitted from a claimed
conformance profile. Document which requirements apply to each profile and
which optional capabilities are not claimed.

## Evidence checklist

| Gate | Baseline finding | Evidence needed before 1.0 |
|---|---|---|
| Normative contract review | Phase 1 draft review complete; management recovery and expiry wording needed clarification | Review every required contract for contradictions, undefined defaults, failure outcomes and implicit Go-only assumptions. Resolve or explicitly scope out open decisions. |
| Package validation | Committed manifest; Go validation passed on baseline | Exact candidate passes protocol-check, schemas, local references, examples, OpenAPI and all applicable fixtures; regenerate and verify manifest. |
| Behavioral suite | 185 fixture files at baseline and registered reference evaluators | Map every mandatory requirement to executable evidence or a justified non-applicability; distinguish reference evaluator results from tests of actual implementation. |
| Minimal controller | Workflow definitions and fake tests exist; normal runtime registers only server.define | Prove a minimal composed controller can accept and execute the required lifecycle with scripted adapters; verify all seven standard operations, and record any approved scope decision explicitly. Do not substitute schema validation or individual workflow tests for this evidence. |
| Recovery and liveness | Durable engine exists; runner drops submissions at queue saturation until next restart | Prove accepted work is rediscovered without silent loss, and waiting, uncertain, interrupted and conflicting work is reconciled under recorded contracts. |
| Management client interoperability | Initial authenticated routes; cancellation/events return not implemented | Verify authorization, exact errors, idempotent replay, expiry and ambiguous acceptance recovery; document optional/unsupported routes and capability discovery. |
| Independent implementability | Rust consumer described in the interoperability plan; limited profile, not full controller | Ensure a human can implement the contract from the pinned package without consulting Go or AI; review examples, public fixtures, error semantics and transport bindings. Independent implementation is welcome but not mandatory. |
| Compatibility and release | No stable release authorized by this assessment | Verify exact-version negotiation and recovery, review breaking changes and migrate or safely suspend old operations, prepare immutable package, review release notes and obtain my approval. |

## Evidence added on main through a858b38c

- Package validation passed for 168 schemas, 145 examples, and 193 fixtures. With Git configured to convert working-tree files to CRLF, a fresh export after the checkout fix preserved LF in all 363 schema, fixture, and manifest JSON files. The Go validator regenerated the exact published manifest. [PR #628](https://github.com/amibamae/gameserver-controller/pull/628)
- Two separately built controller test executables embed different protocol packages. The first accepts provision and is interrupted during create. The second reopens the same bbolt store, preserves the accepted request and fingerprint, exact create input, adapter capability, server lock, and capacity reservation, and suspends before another provider call. The alternate build uses a synthetic version namespace for the candidate schemas. [PR #640](https://github.com/amibamae/gameserver-controller/pull/640), [AMD64 test log](https://github.com/amibamae/gameserver-controller/actions/runs/48434887411/job/148770929627)
- A restarted controller restores the pending provision lock before admitting new work. It rejects a competing request for the same server, accepts an unrelated definition, and discovers and completes the original provision with one provider create. [PR #627](https://github.com/amibamae/gameserver-controller/pull/627)
- The published management submit-decision vector includes expired-key cases for both routes. The restarted controller rejects a modeled expired key for define and per-server start without recording another operation. For an opted-out start, the handler refuses the unsupported operation before checking replay. [PR #598](https://github.com/amibamae/gameserver-controller/pull/598), [PR #603](https://github.com/amibamae/gameserver-controller/pull/603), [PR #610](https://github.com/amibamae/gameserver-controller/pull/610)
- After losing the acceptance response for define, a client using a rotated key for the same actor recovers the original operation URL after restart. A changed request with the same idempotency key receives a conflict. This proves lost-response recovery for define. [PR #584](https://github.com/amibamae/gameserver-controller/pull/584)
- With a start reply withheld after the execution unit starts, a restarted controller inspects the exact unit, verifies readiness for the new runtime, and completes without dispatching a second start. [PR #630](https://github.com/amibamae/gameserver-controller/pull/630)
- The bounded local process transport landed with scripted tests for negotiation, transfer in both directions, and session cleanup. [PR #601](https://github.com/amibamae/gameserver-controller/pull/601)
- Normal startup registers streamed backup when the reference profile opts in. A new controller resumes the original operation from a committed upload, reads back the exact version, and verifies the backup without another upload. Same-length corrupt bytes fail verification. Backup submission and replay also enforce the exact server and environment write scope. [PR #632](https://github.com/amibamae/gameserver-controller/pull/632)

- Restore component tests select a durable verified backup, reopen bbolt and exact staged readback bytes, and retry a read interrupted before its reply. Wrong-version or corrupt staging blocks the game write. Only the active storage read receives the current trusted read-only references. [PR #634](https://github.com/amibamae/gameserver-controller/pull/634), [PR #635](https://github.com/amibamae/gameserver-controller/pull/635), [PR #636](https://github.com/amibamae/gameserver-controller/pull/636), [PR #639](https://github.com/amibamae/gameserver-controller/pull/639)
- Destroy component tests select the completed offline result for the exact current instance, generation, and trusted storage scope. A backup verified by the workflow permits one scripted destroy. A same-length corrupt readback blocks the destroy plan before approval or hosting. [PR #637](https://github.com/amibamae/gameserver-controller/pull/637), [PR #638](https://github.com/amibamae/gameserver-controller/pull/638)
- Normal startup registers `server.destroy` for a reference profile with `allow_destroy: true`. Each destroy needs a verified offline backup and a durable approval for its exact plan. A missing or mismatched approval is refused before any adapter call. The management API now binds a destroy target to `expected_instance_ref`; before this, no destroy could be planned through it. [PR #646](https://github.com/amibamae/gameserver-controller/pull/646), [PR #648](https://github.com/amibamae/gameserver-controller/pull/648)
- Normal startup registers `server.restore` for a reference profile with a `restore` block. The backup is read back through durable, read-scoped storage steps and the exact bytes are streamed to the game. Every restore needs `replace_existing_data` and an exact approval, which is checked and bound immediately before `game.restore`. [PR #649](https://github.com/amibamae/gameserver-controller/pull/649)
- One normally built controller runs define, provision, stop, start, stop, backup, restore, backup and destroy through the management API. After a restart, every submission replays its recorded operation without an adapter call. A named Go validation step fails if this test or the restore and destroy tests are skipped; all three pass on amd64 and ARM64. [PR #650](https://github.com/amibamae/gameserver-controller/pull/650), [test log](https://github.com/amibamae/gameserver-controller/actions/runs/48645839013)
- A lost destroy reply is reconciled after a restart by inspecting the exact instance, with one destroy call. A lost restore reply carries no execution reference, so the restarted controller suspends it for an operator and never restores again. A destroyed reference server refuses re-provision before any adapter call. [PR #652](https://github.com/amibamae/gameserver-controller/pull/652), [test log](https://github.com/amibamae/gameserver-controller/actions/runs/48673057334)

## Concrete follow-up work

1. Finish the reference composition. Restore and destroy now run through
   normal controller startup, and all seven operations run through the
   management API with restart replay (#648, #649, #650). Interruption
   recovery is proven for destroy; a restore whose whole reply is lost goes to
   an operator (#652). Still open: the owner's decision on recreating a
   destroyed reference server (CONFORMANCE_EVIDENCE decision 8). Include all
   seven operations in the exact candidate's verification.
2. Repeat the cross-build protocol recovery check on the exact release
   candidate. Verify that the accepted contract and provider intent survive
   restart and that an unavailable recorded protocol safely suspends.
3. Resolve the open applicability decisions in the
   [reference profile](PROTOCOL_1_0_PROFILE.md) with the owner, including
   any game-adapter duties that require implementation or a scope decision.
4. Record the evidence at the exact candidate commit. Review the mandatory
   conformance groups, including readiness, storage integrity, destructive
   approvals, isolation and privacy. Keep missing or failing requirements
   visible; do not treat passing a subset as a full pass.
5. After independent review and the existing gate passes, prepare a single
   coherent 1.0 version update: VERSION, version-scoped schema IDs and
   references, fixtures, examples, API metadata, compatibility prose and
   implementation constants. Check the entire package for stale draft-version
   references, preserving intentional historical examples. Regenerate the
   manifest and run the full checks on the exact candidate. Publish an
   immutable tag/package only with my approval.

Use the existing coordination registry and separate worktrees for follow-up
changes. Keep the basic standalone implementation simple; optional
infrastructure is not a release requirement. Do not edit production resources
or loosen the safety invariants to make the tests pass.
