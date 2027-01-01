# Core Design and Lifecycle Model

**Status:** Phase 1 specification. This describes design targets, not implemented APIs.

## Purpose

The controller coordinates disposable game-server infrastructure through provider-neutral contracts. The core owns lifecycle policy, authorization, state transitions, recovery, and audit. Adapters make vendor- or game-specific calls and report observed facts. They cannot override core policy.

## Layers

1. **Operator interface:** CLI first; future API or UI may use the same application services.
2. **Application services:** provision, inspect, start, backup, restore, stage, release, roll back, and destroy.
3. **Domain core:** lifecycle state machine, policy, capability checks, compatibility, and operation records.
4. **Ports:** hosting, storage, game-runtime, proxy, and integration contracts.
5. **Adapters:** Vultr, Wasabi, Minecraft/Paper, Velocity, and future implementations.
6. **Infrastructure:** configuration, secret resolution, durable state, audit, and process supervision.

The core must not import provider SDKs or game-specific libraries directly.

## Shared concepts

- **Environment:** an isolation boundary such as production, staging, or a provider-backed test.
- **Logical server:** the durable identity of a deployment, independent of its VM.
- **Instance:** the concrete provider resource that hosts a server.
- **Backup:** a timestamped data snapshot with integrity metadata.
- **Release:** immutable software and configuration artifacts plus a manifest.
- **Bootstrap revision:** a versioned source and configuration reference used to prepare a standard provider OS.
- **Operation:** a durable work request, as defined in the [operation protocol](../protocol/operations.md).
- **Capability:** an operation an adapter declares it supports.
- **Approval:** explicit authorization for a gated action.
- **Secret reference:** a pointer to protected storage, never a secret value.

External resource IDs stay opaque and are scoped to both adapter and environment.

## Lifecycle states

The [lifecycle protocol](../protocol/lifecycle.md) defines the draft state machine:

unprovisioned, provisioning, preparing, restoring, starting, validating, ready, degraded, draining, stopping, backing_up, stopped, destroying, destroyed, and failed.

Keep four kinds of state separate:

- A logical server keeps its identity when its VM is replaced.
- An infrastructure instance is a provider resource that may not exist or may be replaced.
- An execution unit is the process, service, container, or workload running the game.
- An operation tracks one request and its own status and recovery record.

A live process is not proof of readiness. The controller may route players only when the logical server is ready, its readiness evidence is current, and the proxy confirms registration. It MUST NOT route to transitional, degraded, or failed backends.

## Execution model

The first reference is a provider VM prepared by a versioned bootstrap script, with the game managed by systemd. Containers and Kubernetes are not required. The [adapter specifications](../protocol/adapters/README.md) keep hosting, storage, execution, game, and integration behavior separate.

## Durable operations

The [operation protocol](../protocol/operations.md) defines acceptance, status, steps, idempotency, deadlines, retries, cancellation, progress, partial outcomes, reconciliation, and recovery.

At minimum, persist the operation ID and type; protocol version; trusted actor; target server and environment; validated request and secret references; timestamps; status and current step; idempotency key; adapter and provider references; attempts, deadline, outcome, structured error, recovery guidance, and audit links.

Commit an operation record before any external side effect. A lost response does not prove an action failed or succeeded. Reconcile uncertain outcomes before retrying. The protocol does not promise exactly-once execution across provider boundaries.

## Main workflows

### Provision and start

1. Validate the request, environment, policy, and adapter capabilities.
2. Lock the server against conflicting operations.
3. Persist the operation and audit record.
4. Create an instance through the hosting adapter and record its exact reference.
5. Prepare the instance and restore only the explicitly selected verified backup, if required.
6. Start the game.
7. Run game-specific readiness and health checks.
8. Mark the server ready only after every required check passes.

Provisioning does not grant permission to overwrite or migrate an existing world. Record the intent and result of each external step. Reconcile an ambiguous result before proceeding.

### Back up and destroy

1. Verify the exact target and environment.
2. Stop new routing and drain players if a proxy integration is configured.
3. Save and stop the game cleanly.
4. Capture a consistent backup, upload it, and verify its objects and metadata.
5. Record the verified backup.
6. Re-check target identity, authorization, and the backup association.
7. Destroy the provider instance and confirm it is absent.
8. Mark the instance destroyed while retaining backup and release references.

Any save, upload, verification, authorization, or target-check failure stops this workflow. Never use destroy as best-effort cleanup. If the destroy response is ambiguous, inspect the exact provider instance before doing anything else.

### World backup safeguards (planned)

Use one ordered workflow: capture, verify, publish, then prune. Reuse the existing backup and restore workflows; this section describes the remaining runtime integration and acceptance criteria, not a new protocol release gate.

1. **Capture a consistent world.** For offline backups, confirm Paper saved and stopped before reading the world. For scheduled backups while Paper is online, require a tested save/flush and point-in-time snapshot of the full world. Release any temporary save pause promptly, including on failure, and archive the snapshot rather than the changing live directory. If consistency cannot be established, do not publish the capture.
2. **Verify before publishing.** Write each candidate under a unique immutable backup identity bound to its world, environment, source instance, and data generation. Persist that identity before upload; after a timeout or restart, inspect the same candidate before retrying. Verify remote contents against the capture's recorded checksums and validate its game metadata. Only then atomically advance the latest verified backup reference; a stale retry must not replace a newer generation. A failed or uncertain upload leaves the live VM and previous verified backup intact and does not authorize destruction.
3. **Prune only after publication.** Default to five regular backups and five pre-rollback backups, configured and counted independently. Protect the last known-good recovery point and backups in use by a restore or other operation. Before deleting each exact object, recheck scope, references and retention against current state. On uncertainty, skip pruning and alert; retaining extra backups is safer than deleting the last good one.

Track the age of the last verified world backup and alert when it exceeds policy. A nine-hour schedule is a target, not a bound on lost progress during an outage. Object durability and checksum verification do not prove the world is playable. Periodically restore a retained backup into isolated Paper and verify world identity, inventory and progress, not just a successful start.

### Controller disk or host recovery (planned)

Back up controller state independently of world data. Start with an operator-invoked, consistent snapshot of the live state database, checksums, snapshot time, and the compatible controller version and configuration. Keep credentials and recovery keys separately in a protected recovery kit. Recommend 3-2-1 where practical: live state, a backup on independent local media, and an encrypted off-site copy. Reuse operator scheduling and storage rather than adding HA or automatic failover.

For a replacement controller, fence the old controller so it cannot restart or dispatch. Start the replacement with mutating dispatch disabled and reconcile provider inventory, any outstanding provider effects, and verified world backups against the restored state. A stale or missing record means unknown, not absent. Reattach to the verified healthy VM and keep its current world; do not recreate it or overwrite it from an older backup. If ownership or the outcome of an earlier operation cannot be proven, hold mutations and show the operator what must be resolved before resuming. State acknowledged after the last off-host snapshot may be missing; do not claim zero data loss on controller disk failure.

### Billing-aware scaling

Hosting providers such as Vultr bill each instance in whole increments (one hour) from creation until it is destroyed. The core uses each instance for the time already charged:

- `idle_shutdown` is the minimum idle time, not the shutdown time. An idle server can be selected for shutdown during the decision window (by default minutes 53–55 of each hour since creation). Execution starts only after the window closes and the same instance and idle period are rechecked, with the remaining five minutes reserved for shutdown. Until then it stays up, so returning players reuse it instead of starting a new, separately billed instance.
- With a server running, adding capacity also waits for that server's decision window. Starting a server when none is running is never delayed.
- A server whose configured hourly cost is below the owner's threshold skips the window and scales as soon as it is idle.
- The window only decides *when* the core may start a scaling action. Back up and destroy still runs every check above, and a failed check stops it.

The policy lives in `internal/scalingpolicy` and is configured per server under `lifecycle.scaling` (see [configuration](CONFIGURATION.md#scaling-and-billing)). Hosting adapters may declare their billing increment with the `billing_increment_seconds` descriptor constraint. `internal/idlescheduler` applies it: on each tick it reads every managed server's creation time and idle evidence, calls `ScaleDown`, and for billing-aware servers plans during the decision window and requests the stop, verified backup and destroy sequence only afterward through an injected requester, never destroying directly. It fails closed on an unknown creation time, missing idle evidence, an invalid policy or a failed request, and keeps at most one shutdown request in flight per server. Wiring the scheduler into the controller runtime is future work.

### Vertical auto-scaling (planned)

**Status: planned, not implemented.** The controller will be able to move a server to a larger or smaller hosting plan automatically. It sizes the server for the traffic it expects, not only the load it sees now, so a busy server reaches the right plan in one move instead of climbing through several:

- Vertical auto-scaling has its own per-server switch (`scaling.vertical.enabled`), separate from the migration target server options.
- The operator lists the allowed plans for a server in order, from cheapest to most expensive. That ordered list is the server's plan ladder. Auto-scaling never leaves the ladder; only a [manual move](#manual-scaling-planned) can pick another plan.
- **Forecasting load.** Each decision uses a forecast of the server's load over the time a move takes to finish (provisioning, restore, readiness and handover) plus the time the server will then stay on its new plan. The forecast starts from the current load and adds the recent join trend: when players keep joining, it projects that growth forward instead of waiting for the server to fill up.
- **Scaling up can skip rungs.** The controller picks the cheapest rung that fits the forecast with headroom. Under steady growth that is usually the next rung. When many players keep joining and the forecast outgrows the next rung, the controller skips straight to the rung that fits, so one migration replaces a chain of back-to-back migrations. Each skipped migration is one less provision, restore and handover for players to sit through.
- **Scaling down is gradual.** The controller moves down only after sustained low load, and at most one rung per decision. Being one rung too large costs money for the rest of the paid hour; being too small costs players, so the controller is quick to grow and slow to shrink.
- **Staying put.** Because a scale-up targets the forecast with headroom rather than the current load, the server keeps its new plan through the rest of the surge instead of switching again. After a move, the controller holds the new plan for a minimum time before it considers another move in either direction, and it needs the forecast to clear a rung's limit by a margin before it moves, so load hovering near a boundary does not swap servers back and forth.
- Each move is a migration (`server.migrate`) to a **migration target server** on the new plan. The controller provisions the migration target, restores the newest verified backup, and waits for readiness. Then the **migration handover** runs: players are handed over through the proxy from the live server to the migration target, a final backup of the old live server is taken and verified, and only then is the exact old server destroyed. If anything fails before the handover moves players, the migration target is destroyed and the live server keeps serving.
- A migration target server is the only case where more than two controller-managed servers may run. `migration_targets.enabled` decides whether a migration may start one alongside the live server, and `migration_targets.max_servers` caps how many may run at once. Vertical scaling depends on migration target servers, so it stays inactive while they are disabled.
- **Timing.** Moves normally start only inside the billing decision window above, so a server is not replaced partway through an hour that is already paid for. A scale-up is the exception when the forecast says the current plan will run out of room before the window opens: it starts at once, as a manual `immediate` move would, because losing players costs more than the overlap with the paid hour. Scale-downs always wait for the window.
- **With manual scaling.** A manual move pauses auto-scaling until it completes (see [manual scaling](#manual-scaling-planned)). If it leaves the server on a plan that is not on the ladder, the next automatic move goes to the ladder rung that fits the forecast.

The load signals, the forecast's lookback and horizon, the headroom, the hold time and the margin are not designed yet, and neither are their configuration options. Until this is built, change a server's plan by hand. The protocol pieces come with the `server.migrate` schema: an automatic move records `trigger: auto`, the rung it left and the rung it chose, and the forecast that chose it. Conformance vectors will cover choosing a rung (including skipping rungs on a surge and never skipping on the way down), the hold time, and when a scale-up may start outside the decision window.

### Manual scaling (planned)

**Status: planned, not implemented.** An operator can schedule a move to a larger or smaller plan by hand, whether or not auto-scaling is on. A manual request names the target plan: any plan the provider offers in the server's region, not only a rung of the ladder. It also names when the move happens:

| Timing | When it happens | How |
|---|---|---|
| `immediate` | As soon as possible, whatever the billing period. | A live migration starts now, outside the decision window. |
| `end_of_billing_period` | When the server's paid hour ends. | The live migration starts inside the server's decision window (minutes 53–55 by default), to leave time to destroy the old server before the next hour is billed. |
| `next_start` | The next time players start the server. | No migration. The running server is left alone until it stops normally, which is the idle shutdown once everyone has left. The next boot from a lobby join provisions the new plan and restores the newest verified backup. If the server is already stopped, the new plan applies at its next start. |

`immediate` and `end_of_billing_period` use the live migration described above. A migration target on the new plan is provisioned and passes readiness. Players are handed over through the proxy, and the old server's final backup is verified before the exact old server is destroyed. Failure before the handover destroys the migration target, and the live server keeps serving. The usual limits apply: if `migration_targets.enabled` is `false`, or `max_servers` is reached, the request stays pending and shows the reason.

- **One pending change per server.** It can be listed and cancelled before it starts. Replacing it needs an explicit replace. A manual move is a `server.migrate` operation with `trigger: manual`, so it is durable, idempotent and audited like any other operation.
- **With auto-scaling on**, a manual request takes precedence. Auto-scaling pauses for that server until the manual change is complete. For `next_start`, that is when the next start applies the new plan. Auto-scaling then resumes. The operator is told this in the response, in the controller log, and through the configured notifiers (a new `scaling.auto_paused` / `scaling.auto_resumed` event pair). The message also says how to turn auto-scaling off.
- **Turning auto-scaling off or on.** A per-server command overrides `scaling.vertical.enabled` without editing the configuration. The override is stored durably in the controller state and wins until it is cleared, after which the configured value applies again. It will be a management API route (`PUT /v1/servers/{server_id}/scaling` with `auto: enabled`, `disabled` or `config`, needing a new `server.scaling.manage` permission) with a command-line wrapper.

The protocol pieces are not published yet. They come with the `server.migrate` schema: the `trigger`, `target_plan` and `timing` fields, the scaling override resource, the permission, the two notification event types, and a conformance vector for timing selection, auto-pause precedence and pending-change replacement.

### Restore and stage

Restore one identified backup. Check its integrity and version compatibility; require approval when replacing data or crossing a major-version boundary. Reject archive traversal and unsafe symlinks.

For staging, record the selected production backup and timestamp. Give staging read-only production access, restore into staging-owned storage, and block any path that can write the staged world back to production. Keep the deployment until an operator accepts, rejects, or retires it.

## Concurrency and recovery

Use an exclusive per-server lock for mutations to runtime or data. Backup, restore, upgrade, stop, and destroy must not race. Record the owning operation and deadline. Inspect and reconcile a stale lock before releasing it.

After a restart, inspect every non-terminal operation. Resume only when safe; otherwise reconcile it or suspend it for an operator. An unresolved operation blocks conflicting work on that resource.

Use the structured errors in [common protocol types](../protocol/common-types.md): validation, authorization, unsupported capability, not found, conflict, transient, provider failure, integrity failure, compatibility failure, safety blocked, timeout, cancelled, and internal. Redact secrets and unnecessary player data.

## State and audit

Persist environment and server definitions, resource references, lifecycle state, operation and recovery records, backup and release manifests, approvals, adapter versions and capabilities, and audit events.

Audit records identify the actor, action, target, time, decision, and outcome. Link operation history to the audit trail, but keep separate integrity and access controls. Define retention and integrity requirements before production.

## Phase 1 excludes

Phase 1 has no production credentials or calls to Vultr, Wasabi, Velocity, or live Minecraft. It does not provision, back up, restore, route, destroy, promote updates, migrate worlds, or implement telemetry. The language, database, and job queue are not yet selected.

Phase 1 is complete when maintainers review and agree on the contracts, schemas, state model, fake adapters, and contract tests.

## Deferred idle shutdown policy (after Protocol 1.0.0)

**Design only.** Do not wire this into normal controller startup before stable Protocol 1.0.0 and an isolated Proxmox + Wasabi rehearsal of the manual lifecycle, including verified backup, restore, and interruption recovery. This is not a release gate and does not change currently supported configuration. The scheduler experiments in [PR #555](https://github.com/amibamae/gameserver-controller/pull/555) are component evidence, not deployment authorization.

Keep three per-server decisions independent:

- **Whether to idle-shut down:** a 15-minute continuously empty interval by default, an operator-selected duration, or disabled. Unknown player state is not empty. Honor intentional stops.
- **When to run it:** billing-aware by default, independently disableable. For an hourly increment measured from instance creation, decide from minute 53 inclusive to minute 55 exclusive, target execution at 55:00, and expire the attempt at 60:00. Without billing awareness, use the first eligible check after the idle minimum; normal timeouts and safety checks still apply.
- **What happens to the VM:** stop and retain is an explicit per-server opt-in, not a Proxmox provider default. Start with an explicitly opted-in retained Proxmox VM for the isolated rehearsal. Destroy is explicit opt-in for a controller-owned disposable VM on either provider, only after a verified authoritative backup and the required approvals. Stopping Vultr alone does not stop instance billing. Neither the host nor an unrelated VM is a valid target.

YAML sets the starting policy. A later, authorized per-server override should persist across controller restarts and be resettable to the YAML baseline without restarting or reprovisioning the guest. Invalidate unstarted plans when settings change; never extend an accepted attempt's cutoff or clear an operator hold through a policy edit.

Persist the controller-authored cutoff with the accepted automated operation. At 60:00, do not dispatch a new automated stop or delete on that attempt. If backup verification completes at 60:01, retain the valid backup and the VM; late verification is not permission to destroy. Reconcile ambiguous provider actions instead of assuming they were canceled.

**Clean billing cutoff miss:** when time runs out and all prior effects are known or safely reconciled, open a durable, per-server incident and notify the operator. While idle shutdown remains enabled and the server eligible, retry at most once in each later eligible billing window after fresh idle, exact-instance, ownership, generation, backup, dependency, authorization and timing checks. Preserve the last known-good backup. Deduplicate and rate-limit ongoing notices with missed-window count, known cause/VM state and next retry; send one resolution notice after an eligible retirement succeeds or the blocking condition is verified cleared. Pause if players return or the policy is disabled, and report the pause rather than claiming recovery. A clean timing miss does not consume the upstream-failure retry budget.

**Actual upstream failure or uncertain effects:** retain existing safeguards. Alert on the first failed or timed-out backup; allow at most one automatic retry in a later eligible window after fresh dependency and server checks, and never retry an unresolved provider effect. A second upstream failure opens a durable operator hold, suppressing automatic idle shutdown and its retry/restart loop across billing windows and controller restarts. Only an authenticated, scoped operator re-arm permits a new eligible attempt; alert acknowledgment is not authorization. Manual stops and independent scheduled backups keep their existing policies.

### Adaptive idle-retirement timing (future)

After the base billing-aware policy and lifecycle are proven, use one bounded per-server retirement-duration estimate to maximize useful paid runtime while reserving enough time for safe completion. This is a separate enhancement, not part of the dormant planner or a prerequisite for the first authorized rehearsal.

- Measure end-to-end elapsed retirement duration from execution to confirmed completion, including saving, graceful shutdown, backup upload and independent verification, the retirement restore/boot check when required, provider action and final verified VM absence (destroy) or stopped state (retain). Keep bounded local phase and total-duration history, separately for each server, hosting/storage profile and selected VM action. Do not treat incomplete, failed, or unknown-outcome attempts as successful duration samples; keep their outcomes and elapsed evidence for incident reporting.
- Use a conservative estimate: the slowest recent comparable successful duration when there are too few samples for a percentile, and a recent 95th percentile once representative samples are sufficient. A finite rolling window (for example, 20 completed retirements) is enough for the initial design. Use a conservative fallback when history is missing or no longer comparable; do not claim the estimate is a reliability guarantee.
- Schedule **execution target = billing cutoff − reserved retirement duration − one-minute buffer**, with a two-minute planning window ending at that target. For hourly billing, the completion target is 59:00; the hard dispatch cutoff remains exclusively 60:00. A four-minute fallback reserve gives the normal 55:00 execution target and 53–55 planning window. A measured seven-minute reserve gives a 52:00 target. With strong evidence, later targets can maximize paid uptime. Proposed hourly bounds are an earliest execution target of 45:00 and latest of 58:00 (at least one minute for retirement plus the safety buffer). Treat these as future defaults, not current YAML keys or universal provider timing. If even the earliest permitted target cannot accommodate the conservative reserve, report insufficient runway and re-evaluate at a later eligible window rather than knowingly starting a late retirement.
- Adjust the same reserve, not a second independent scheduler. Raise it promptly if new measurements require more time; after a clean cutoff miss raise it by at least one minute for the next eligible window where there is safe runway. After three consecutive successful eligible retirements, reduce the reserve toward the recent conservative estimate by at most one minute, never below that estimate or the minimum reserve, and restart the success counter. Reset consecutive-success evidence on another clean miss. The target therefore returns gradually toward the measured safe timing, or the normal fallback with no reliable history. Do not drift later merely because time passes or no players join.
- Persist the effective reserve, missed-window and consecutive-success evidence with the server policy/incident across restarts. Re-evaluate the estimate if the instance or workload/profile changes; use the current instance's billing origin, never extend an already accepted cutoff, and invalidate unstarted plans on policy or instance changes. Disabling billing awareness disables adaptive billing timing. The idle minimum, exact identity, verified backup, approvals, ownership, occupancy, reconciliation and hard exclusive cutoff never become adjustable through this feature.

Verify with a controlled clock and a normally started controller using a reopened durable store: boundary dispatch at 59:59, refusal at 60:00 and 60:01; phase and total-duration measurements, missing/small samples, slower worlds and backups, different VM actions and profile changes, one-minute completion buffer, insufficient runway, repeated clean misses, per-window retry and deduplicated alert/recovery; prompt reserve increases and gradual recovery after successful groups of three; independent servers, disabled timing, new instance, changed policy, returning players and controller restart; unknown provider reconciliation and actual repeated upstream failure with durable hold and authenticated re-arm; no late or duplicate dispatch, loss of authoritative backup, or unintended effect on manual and scheduled operations. Wire explicit stop-and-retain first, then rehearse the manual lifecycle on isolated resources with staging-only storage before enabling any automated retirement. Do not bypass existing safeguards to meet a billing deadline.

### Boot-test the retirement backup before deletion

For optional automated retirement of a disposable Paper backend, add a restore
check after remote backup verification and before promoting the retirement
backup to known-good or authorizing destruction. This is planned runtime
behavior, not a requirement for freezing Protocol 1.0.0.

1. Close admission, confirm the server is empty, save, and stop the original
   Paper process cleanly. Upload the offline capture and verify checksums by
   reading back the exact remote backup version.
2. Restore those bytes into a fresh scratch directory. The same disposable
   VM may host the test; it does not need a second VM. Boot pinned Paper
   against the scratch copy on a private test listener that Velocity never
   registers or routes to. Keep the original world untouched and prevent
   the test process from writing to live world or backup paths.
3. Require a fresh Paper `Done` from that invocation and verify the expected
   world identity and generation. In staging, also check a known in-world
   marker. Stop the test process cleanly and discard the scratch copy.
   Paper can save to scratch on exit; do not upload that copy or take a
   second backup.
4. Recheck demand, the deadline, exact VM identity, world generation and
   approval before delete dispatch. Failed or unclear verification retains
   the VM and prior known-good backup. Expiry retains the VM even if the
   candidate later verifies. If players return before delete dispatch,
   abandon deletion and reuse the original VM when ready. After dispatch,
   reconcile the original delete; never assume it can be canceled.

Measure the complete sequence in staging, including readback and the scratch
boot. Do not assume it fits the five-minute billing window or skip a check to
avoid another increment. Keep periodically testing independent restores on
a fresh guest; the same-VM boot check does not replace that rehearsal.

### Reference lifecycle operator decisions

- **One lifecycle authority per server.** GSC is the default authority for an enrolled server. The operator may turn off GSC lifecycle automation and delegate start/stop authority to Pterodactyl or systemd. Systemd can execute GSC's commands without being a second authority. No restart policy may undo an intentional stop or compete with the chosen authority.
- **Readiness is evidence after restore, not permission to overwrite.** Restore only a selected, verified backup onto the correct isolated or safely stopped target with the normal safeguards. A fresh Paper `Done` message from the expected process invocation, after restoring the expected world, is startup evidence. It is not backup verification, world identity proof on its own, or permission to restore over a running world. Check the expected world and readiness before routing players back.
- **Unknown provider outcomes require reconciliation.** Inspect the original operation and exact resource before another create or delete. If ownership or outcome still cannot be proved, stop automatic mutations and send a link to the authenticated, operation-scoped review screen. Viewing or acknowledging a notification does not authorize a mutation. Require a deliberate authorized choice, recheck the evidence, and audit the outcome.
- **Reuse the existing VM when players return.** Recheck demand before stopping and again before dispatching destroy. If shutdown has not started, drop the idle plan. If a stop or backup is in progress, allow it to reach a safe point, skip deletion if it has not been dispatched, and reuse or restart the same VM once its state and readiness are confirmed, unless the operator intentionally stopped it. Keep waiting players in the lobby during the transition. If destroy has already been dispatched, reconcile it; provision one replacement from the verified backup only when the old VM's destruction is verified, its capacity reservation is released, and demand still exists. A timeout or unknown outcome never authorizes a second VM.
- **Estimate time until players can join, not VM boot time.** If the existing VM is reusable, estimate only the remaining work to confirm its state, make Paper ready, and route players back. If destruction was already dispatched, include the remaining time to verify the old VM is gone and release its capacity, then provision, restore the verified backup, wait for fresh game readiness, and confirm routing. Use observed timings from the matching hosting and restore path, update the range as stages complete, and do not count finished work again. If the provider outcome is unknown, a safety hold blocks progress, or there is not enough timing evidence, show the current stage without a countdown. An ETA never bypasses a safety gate or starts a second VM.
- **Measure verified destruction in existing operation history.** Persist the first delete dispatch, the time the provider confirms the exact VM is absent, and capacity release if it occurs separately. A provider acknowledgment is not destruction. Tie timestamps to one operation so retries and controller restarts do not restart the clock or double-count samples. Use completed measurements from comparable hosting setups for the replacement ETA; keep failed and unresolved destroys visible, but never count them as fast or completed. Collect initial samples in the authorized disposable rehearsal. No new telemetry service or extra VM destruction solely for timing is required.
