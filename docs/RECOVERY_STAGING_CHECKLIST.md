# First live recovery rehearsal checklist (issue #425)

**Status: NOT RUN.** This is a checklist for the first live rehearsal. Do not execute any of it without separate, recorded owner approval. It was adapted for Proxmox from closed PR #424's Vultr runbook (`docs/RECOVERY_STAGING_RUNBOOK.md` on `refs/remotes/origin/pr-424`) and complements [MINECRAFT_STAGING.md](MINECRAFT_STAGING.md). Tracks issue #425.

Evidence column legend: **Awaiting live proof** (nothing yet), **Component test** (covered by a Go test with fakes, no live system), **Running controller** (covered through a running controller; none today, because `controller serve` registers only `server.define`, `internal/controllerruntime/runtime.go:26`).

## Scope (exactly this, nothing more)

- ONE disposable VM on the owner's "Milky Way" Proxmox host.
- A throwaway Paper world. Never production data.
- A staging Velocity proxy with an isolated staging backend.
- Wasabi storage limited to a staging bucket or prefix with least-privilege keys.
- No Vultr, no spend, no public traffic cutover, no automatic VM destruction.

## Preconditions (all must be true before starting)

| # | Item | Evidence |
|---|------|----------|
| P1 | Owner approval recorded (who, when, link) and attached to this checklist | Awaiting live proof |
| P2 | Exact controller SHA recorded; binary built from that SHA | Awaiting live proof |
| P3 | Controller config has recovery opted in AND automatic destruction disabled; `go run ./cmd/config-check` passes | Awaiting live proof |
| P4 | Credentials supplied only via systemd credentials (`LoadCredential=`); never in args, env dumps, journald or this checklist | Awaiting live proof |
| P5 | Proxmox VM ID recorded; snapshot taken before the test and its name recorded | Awaiting live proof |
| P6 | SSH host keys pinned in the controller known-hosts; no TOFU | Component test (host-key handoff tests, `internal/hosthandoff`); live pin Awaiting live proof |
| P7 | Velocity staging backend registered and reachable only from the staging proxy | Awaiting live proof |
| P8 | `server.recover` and Paper game/execution adapters exist in the controller under test | `server.recover` can be enabled with a [`recover` block](CONFIGURATION.md#reference-recovery) (offline tests: `internal/controllerruntime/runtime_reference_recover_test.go`). The Paper game and execution adapters are still missing. Awaiting live proof; see #425 |
| P9 | Wasabi key can read/write/delete only the staging prefix; confirm a read of a production key is denied | Awaiting live proof |

## Backup retention (applies to every scenario)

Rules (from MINECRAFT_STAGING.md): keep FIVE verified routine backups and FIVE separate verified pre-rollback backups; `latest` moves only to a newly verified routine backup; after a failed verification, never move `latest` and never prune.

For each of the ten backups, verify by independent readback from a host other than the VM, recording:

1. Object size equals the manifest size.
2. Full-object SHA-256 equals the manifest value.
3. Object version ID equals the manifest version ID (bucket versioning on; reject any object with no version ID).

| # | Item | Evidence |
|---|------|----------|
| B1 | Five routine backups verified (size, SHA-256, version ID) | Awaiting live proof |
| B2 | Five pre-rollback backups verified, in a separate prefix | Awaiting live proof |
| B3 | A failed verification stops pruning and leaves `latest` unmoved | Awaiting live proof |
| B4 | Sixth routine backup prunes only the oldest, only after its own verification | Awaiting live proof |
| B5 | Readback refusal logic at the workflow boundary | Component test: `TestServerDestroyRefusesResolverReadbackErrors`, `TestServerDestroyRefusesUnverifiedOrUnknownReadback` (interface-level only; see [RECOVERY_RESOLVER_GAPS.md](RECOVERY_RESOLVER_GAPS.md)) |

## Scenarios

Before each: record the Velocity backend state, the systemd `InvocationID` of the Paper unit (`systemctl show -p InvocationID <unit>`), and the latest operation record ID. Trigger faults only through the controller's durable operation path, never an SSH `systemctl restart`. Operation records are read via the management API (record IDs only).

### S1 False alarm

- Fault: one unhealthy probe, then healthy.
- Expected: operation record absent or `succeeded` with no mutating steps; no save, no restart; `InvocationID` unchanged; Velocity backend never drained or re-registered.
- Pass: all three hold. Fail: any restart, drain, or save request.
- Evidence: Awaiting live proof.

### S2 Failed save

- Fault: make `game.save.request` fail (read-only world directory on the VM).
- Expected: restart step never dispatched; operation `failed` or `needs_operator` with the save step failed; Velocity backend left drained; `InvocationID` unchanged; no hosting create/destroy calls.
- Pass: no `execution.unit.restart`, no new invocation. Fail: any restart without a confirmed same-operation save.
- Evidence: Awaiting live proof.

### S3 Port answering early

- Fault: restart; a TCP listener answers before Paper finishes loading.
- Expected: readiness step stays pending until a `Done (` line appears in the NEW invocation's journal; backend not re-registered while only the port answers.
- Pass: re-registration occurs only after the fresh controller readiness assertion. Fail: any re-registration on port-open alone.
- Evidence: Awaiting live proof.

### S4 Stale Done line

- Fault: old invocation's journal contains `Done (`; the new invocation has not printed one.
- Expected: `InvocationID` after differs from before; readiness check rejects the old line (journald query scoped to `_SYSTEMD_INVOCATION_ID=<new>`); backend stays drained until the new invocation's own `Done (` appears.
- Pass: the accepted `Done (` line carries the new InvocationID. Fail: acceptance of a line from the old invocation.
- Evidence: Awaiting live proof.

### S5 Restart timeout

- Fault: delay Paper shutdown past the bounded graceful-stop window (no force kill; a forced stop needs separate owner approval).
- Expected: step result `unknown` or `timed_out`; operation `needs_operator` or reconciling, no blind retry; backend stays drained; no new VM.
- Pass: reconcile reads the exact unit state before any further action. Fail: second restart dispatched without reconciliation, or a forced kill.
- Evidence: Awaiting live proof.

### S6 Controller crash/restart after dispatch, before result recorded

- Fault: kill the controller after `execution.unit.restart` dispatch is journaled but before its result is recorded; restart it.
- Expected: the operation resumes from durable state; the step is reconciled against the unit's `InvocationID` (changed means it ran; unchanged means it did not), never replayed blindly; exactly one restart overall; final `InvocationID` differs from the original by one transition.
- Pass: one restart, correct final state, backend re-registered only after readiness. Fail: duplicate restart or lost operation.
- Evidence: Awaiting live proof. Crash reconciliation for destroy is Component test (`server_destroy_reconcile_characterization_test.go`); recover path not on main.

### S7 Backup readback corruption

- Fault: in the staging prefix only, replace or truncate the object (or point the manifest at a wrong version) for one backup.
- Expected: independent readback fails (size, SHA-256, or version); that backup is not marked verified; `latest` and other nine backups unchanged; nothing pruned; any destroy plan refuses, `hosting.instance.destroy` never called, approval authorizer not called.
- Pass: all hold. Fail: corrupted backup accepted.
- Evidence: workflow refusal is Component test (interface-level, `TestServerDestroyRefusesResolverReadbackErrors` and siblings). Real storage detection: Awaiting live proof (no production resolver on main).

### S8 Actual restore of a verified backup

- Action: restore one verified backup (routine and, separately, pre-rollback) into a separate test directory or second VM directory. Never over the live world.
- Integrity check: SHA-256 of restored files vs manifest; `level.dat` present; the known world marker file's SHA-256 matches; optionally boot a second isolated Paper runtime on a different port and confirm the marker in-game.
- Pass: all checksums match and the live world's own checksums are unchanged. Fail: any mismatch, or any write under the live world path.
- Evidence: Awaiting live proof.

## Abort criteria

Stop immediately and leave all state for inspection if any occurs:

- A production host, world, bucket or key is touched, or a credential appears in a log.
- Any `hosting.instance.create/destroy` call occurs (none are expected).
- A restart happens without a same-operation confirmed save.
- Any verification (size, SHA-256, version ID) fails unexpectedly outside S7.
- Controller state diverges from observed VM state and cannot be reconciled.
- Velocity routes players to a drained or unready backend.

## Evidence capture and privacy

- Keep: operation record IDs and step outputs, controller SHA, InvocationID before/after, Velocity backend state transitions with timestamps, journald `Done (` line from the new invocation, object sizes, hashes and version IDs.
- Strip before keeping: player chat, player names, and IP addresses. Filter journald with `_SYSTEMD_INVOCATION_ID` and a `Done (` match instead of exporting full logs. The throwaway world has no real players; keep it that way.
- Never keep credentials, tokens or key material. Attach redacted evidence to #425 only with owner approval.

## Teardown and rollback

- Teardown: the operator destroys only the disposable VM, through Proxmox, by hand. Never through the controller or other automation. Confirm the VM ID matches P5 first.
- Delete only staging-prefix objects, by the operator, after evidence is captured.
- Rollback: restore the Proxmox snapshot taken in P5; re-drain or remove the staging Velocity backend; revoke the staging Wasabi key; confirm production is unchanged.

## Deferred: Vultr-specific validation

Not part of this rehearsal. Track separately, after the Proxmox rehearsal: Vultr instance identity via link-local metadata, provider-side destroy confirmation, billing and quota behavior, Vultr API timeouts, and the `scripts/recovery/staging_live.py` harness from #424. No Vultr resources or spend are authorized by this checklist.
