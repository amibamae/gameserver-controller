# Agent handoff

Written 2026-11-11, last updated 2026-11-15. It is for another AI agent (Claude, ChatGPT Codex or another) or a human taking over when the previous session can't continue. It reflects the state at the time of writing, so check `git log`, open PRs and remote branches before acting. The repository is `amibamae/gameserver-controller` (Go). The protocol version is in [protocol/README.md](../protocol/README.md).

Statements about the runtime were corrected on 2026-12-22. For current evidence use the [conformance evidence map](CONFORMANCE_EVIDENCE.md), and for priorities use [CLAUDE.md](../CLAUDE.md) and the [roadmap](ROADMAP.md). The dated sections below are history.

Read [CLAUDE.md](../CLAUDE.md) first. Its rules are standing requirements from the project owner and apply to every agent, whatever tool runs it. [AGENTS.md](../AGENTS.md) points here for tools that read that file instead.

For retired branches and recovered work, use the [archive index](ARCHIVED_WORK.md) before starting a new task or recovering older code.

## Protocol 1.0 evidence — retained idempotency key

Reviewed main at `967b8d3` against [the stabilization gate](PROTOCOL_STABILIZATION.md)
and [mandatory conformance groups](../protocol/conformance/requirements.md#4-mandatory-test-groups).
The draft package has 186 fixtures. Package validation checks examples, schemas and
reference outcomes. A pass for a fixture alone leaves controller behavior unknown.

| Published behavior | Executable evidence (path and Go test) | Boundary |
|---|---|---|
| Local schemas and references | `internal/schemaregistry/registry_test.go` — `TestLoadEmbeddedSchemasAndValidateInputs`, `TestLoadRejectsExternalSchemaReferences` | Registry |
| Lifecycle transitions and define | `internal/protocolstate/transition_test.go` — `TestServerTransitionsMatchDraftTable`; `internal/controllerruntime/api_test.go` — `TestAcceptRunsServerDefineToSucceeded` | Transition rules; runtime acceptance, runner, durable server and replay |
| Protocol negotiation | `internal/adapterprocess/adapterprocess_test.go` — `TestServeNegotiatesVersionAndRejectsStreamsAndMismatchedVersions` | Process transport |
| Crash around a mutating dispatch, reconciliation before retry | `internal/workflow/fault_crash_test.go` — `TestFaultControllerCrashAroundDispatch`, `TestFaultUnclearProviderAnswerIsReconciledBeforeRetry` | Engine and simulated provider |
| Network capability prerequisites and SSH handoff | `internal/controllerruntime/adapter_integrations_test.go` — `TestNetworkRequirementsMatchConformanceVector`; `internal/hosthandoff/hosthandoff_test.go` — `TestMatchesTheHandoffVector` | Controller planning and handoff component |
| Routing readiness and transfer outcomes | `internal/velocityproxy/adapter_test.go` — `TestRegisterRejectsStaleOrMismatchedReadinessWithoutSideEffects`, `TestTransferReportsOneOutcomePerSession` | Adapter |
| Backup proof and destructive gates | `internal/workflow/fault_backup_test.go` — `TestFaultUploadAcknowledgmentIsNotBackupProof`; `internal/workflow/fault_destroy_test.go` — `TestFaultBackupThatIsNotVerifiedBlocksDestruction` | Workflow with simulated effects |
| Staging isolation | `internal/wasabistorage/staging_write_conformance_test.go` — `TestStagingWriteConformanceDeniesProductionTarget`; `internal/wasabistorage/staging_delete_conformance_test.go` — `TestStagingDeleteConformanceDeniesProductionTarget` | Storage adapter |
| HTTP submission, ambiguous acceptance, scope changes | `internal/managementapi/servers_test.go` — `TestSubmitDecisionsMatchThePublishedVector`; `internal/managementapi/acceptance_recovery_test.go` — `TestLostDefineResponseReplaysWithoutNewOperation`, `TestLostDefineResponseDoesNotBypassRevokedScope` | HTTP handler and durable acceptance |
| Retained key after define record expiry | `internal/managementapi/operation_expiry_test.go` — `TestDefineRetryAfterOperationExpiry` | Reopen temporary bbolt store after simulated retention; two identical POST retries return 409 `core.operation.idempotency_key_expired`, no Location, no recoverable operation |

The gap this review named next, a retained key on
`POST /v1/servers/{server_id}/operations`, is closed by `TestSubmitRetryAfterOperationExpiry`
(`internal/managementapi/submit_expiry_test.go`) and, after a controller restart, by
`TestPerServerManagementSubmitRefusesExpiredOperationAfterRestart`
(`internal/controllerruntime/runtime_management_submit_test.go`).

This table covers one review at `967b8d3`. Since then all seven standard operations run
through one normally built controller with scripted adapters
(`TestManagementRunsTheSevenStandardOperations`). The supervised reference-stack
backup and independent artifact readback still require an isolated deployment.

## Code health requirement (applies to all new and changed code)

The owner requires this for all work. The full text is in CLAUDE.md, "Code health for new and changed code". In short:

- **Functions:** complexity 10 or less, never above 15. Nesting 3 levels or less; use early returns.
- **Conditions:** at most 3 boolean operators in one `if` or `return`. Move a longer condition into a named predicate with the same logic.
- **Duplication:** no copied blocks of 5 or more lines.
- **Files:** one responsibility per file, aim for under about 500 lines, and split into sibling files past about 800.
- **Parameters and errors:** at most 5 parameters, and no silently discarded errors.
- **Tests:** cover every new branch and pin its exact error messages. Before a refactor, write characterization tests and run them green on the old code.
- **Before merging:** if the repowise MCP tools are available, run `get_health` on the changed files. Each changed production file should score 7 or more, no file should get worse, and the scores go in the PR.
- **Exceptions:** skip a rule only when meeting it would make the code worse, and say why in the PR.
- **Scope:** apply the rules to code you add or change. Don't rewrite unrelated code to meet them.

If the repowise tools aren't available, you can measure complexity with a cyclomatic-complexity tool such as `gocyclo`. Don't add any tool to the repository or CI without a `THIRD_PARTY_NOTICES.md` entry whose license you have checked at its source.

## Raising code health (history, 2026-11-14)

**Superseded.** The delivery priorities in [CLAUDE.md](../CLAUDE.md) replaced this one: code health applies to code you add or change, and debt that blocks delivery comes first.

**Priority at the time.** Raise code health across the repository before starting roadmap features. Keep the existing target of 7–8 for the repository average and report scores for each changed file. Use the hosted index to rank candidates and the same local analyzer on base and branch to measure patches. The hosted index was last observed at `354ee6a`, before the backup merge.

- Backup #258 merged at `c839fd1` after green CI. It cleared all 22 changed-function findings. Local Repowise moved `server_backup.go` from 5.37 to 10.00, and every changed production file scored at least 8.04.
- The next health patch separates Vultr request identity and provider checks from the pilot provisioner. It lives on `codex/refactor-pilot-vultr-request` in `/private/tmp/gsc-pilot-vultr-health`. A characterization test pins the resource label and validation order. Local scores for the initial patch are 7.60 for `provisioner.go`, 9.23 for the provider checks and 10.00 for request preparation.
- Claude’s unpublished scopes stay on hold until the original changes are available. See the ownership table below. Continue with available hotspots in the pilot and production paths.

The owner's goal is a repowise average health of **7–8**. The method:
- one PR per file group;
- characterization tests first, green on the old code;
- behaviour-preserving changes only: same error messages, check order, persisted formats, order of database writes, and transaction boundaries;
- merge after green CI.

**Done and merged:**

| PRs | What |
|---|---|
| #179–#245 | `cmd/protocol-check` splits; `plugins/velocity`; `vultrapi`, `velocityproxy`, `pilot-capacity-check` and test-file deduplication; `pilothandoff.Run`; `storeEncryptedCredential`; `Engine.dispatch`; `validateServerNetwork`; backup `BuildPlan`; provision `CheckPreconditions`; `RecoverSealedCapture`; seven named conditions |
| #246–#251 | backup `CheckPreconditions` (107 → 9) and `validateServerBackupProfile` (46 → 6); `captureinvoke` `Invoke` and `authorizeCapture`; engine `advanceLocked` (48 → 6); `store/capacity.go` deduplication (35 → 14); `server_destroy` reconcile and `CheckPreconditions` (44 → 5) |
| #252 | the code-health rule in CLAUDE.md |

**Scores at the last re-index (`09ec291`):**
- Repo average 5.88 → **6.21**; production average 5.15 → 5.50.
- Hotspot average 3.94. Repowise deducts for recent churn, and refactors are churn, so this deduction decays over time.

**Scores at the re-index of `354ee6a` (2026-11-14), after Codex's #254, #256 and #257:**
- Repo average **6.26**; production average 5.56.
- `store/logical_servers.go` 8.47.
- `cmd/supervised-pilot/provision.go` 8.58; `cmd/supervised-pilot/main.go` 5.37, still with a function at complexity 47.
- `server_destroy_plan.go` 9.23, `server_destroy_completion.go` 7.95, `server_destroy_reconcile.go` 6.62; `server_destroy.go` still 1.0 at 457 lines.

### Who owns what (check this before you start anything)

Claude resumed on 2026-11-26 with the three Claude rows below. Codex is continuing the rest of the code-health backlog. Check the published branches and open PRs before resuming any scope.

| Owner | Files | Branch or PR | Status (2026-11-14) |
|---|---|---|---|
| Codex | `internal/workflow/server_backup*.go` | #258 merged | completed |
| Codex | `internal/workflow/server_destroy*.go` | #257 merged | `server_destroy.go` still 1.0; further work is Codex's |
| Codex | `cmd/supervised-pilot/*` | #256 merged | `main.go` still 5.37; further work is Codex's |
| Codex | `internal/controllersetup/installer.go`, `cmd/controller-setup/*` | local branch `codex/controller-setup-apply` | **uncommitted** in Codex's checkout on the owner's Mac; not on GitHub yet |
| Codex | `docs/ROADMAP.md` estimates | #255 | open |
| Codex | `internal/workflow/readiness.go` | `codex/refactor-readiness-results` | Evidence validation refactor; local score 7.43 → 7.72, maximum complexity 18 → 15 |
| Codex | `internal/store/logical_servers.go` | #254 merged | done (8.47) |
| Codex | `internal/workflow/server_provision*.go` | `codex/finish-provision-health` | Continuing the five published Claude commits from `3f68309`; local worktree `/private/tmp/gsc-finish-provision-health`; checker passed; local provision score 6.25 → 7.17 after extracting plan, preconditions, reconciliation, completion and results; extracted files score 8.58–10.00 |
| Codex | `internal/workflow/server_restore*.go` | `codex/finish-restore-health` | Five published Claude commits rebased locally in `/private/tmp/gsc-finish-restore-health`; focused restore suite and checker passed after correcting schema-first test expectations; score and full validation pending |
| Claude | `internal/workflow/server_start*.go`, `server_stop*.go` | #446 merged | done (2026-11-26): split into plan, preconditions, reconcile, completion and lifecycle files plus shared `runtime_step_*` helpers; no function over 10; was 5.61 and 4.84, re-index pending |
| Claude | `internal/workflow/file_stream_broker*.go` | #447 merged | done (2026-11-26): split into record, staging and stream files; no function over 10; was 4.72, re-index pending |
| Claude | `internal/store/record.go` | #445 merged | done (2026-11-26): no function over 8; was 5.09, mostly churn, re-index pending |
| Codex | `internal/store/bolt.go` | `codex/recover-claude-store` merged | done (9.0) |
| Codex | `internal/wasabistorage/adapter.go`, `internal/capturestage/files.go` | `codex/recover-claude-storage` merged | done (9.0 each) |
| Codex | `cmd/complexity-check/*`, its CI step | #260 merged | checker runs on PRs |
| OpenCode | `plugins/velocity/src/**` | `feat/velocity-bridge-disable-start-locks` | **done locally** (2026-11-15): the 3 hard start-up locks (token-file perms, loopback bind, fallback in `velocity.toml`) are now disableable via a `[security]` table — `enforce-token-permissions` (default on), `enforce-loopback-bind` (default on), `enforce-fallback` (default **off**, since the controller registers the fallback backend at runtime). 41 tests green. 5 commits: `4049b0b`→`2cb8b4a`→`29b836e`→`6643885`→`6e7d2a0`. Owner-authorized to review and merge once green; review in progress, not yet pushed. |
| Claude | `internal/store/capacity.go` | #452 merged | done (2026-11-27): split into 9 files, no function over 7; was 3.61, re-index pending |
| Claude | `internal/adapter/adapter.go`, `internal/captureinvoke/runtime.go` | #454 merged | done (2026-11-27): no function over 9; was 3.90 and 3.93, re-index pending |
| Claude | `internal/workflow/engine.go` | #453 merged | done (2026-11-27): split into 11 files, no function over 10; was 4.05, re-index pending |
| Claude | `internal/wasabistorage/operations.go` | #451 merged | done (2026-11-27): split into 7 files, no function over 8; was 5.93, re-index pending |
| Claude | `cmd/protocol-check/unit_restart_conformance.go`, `cmd/protocol-check/backup_capture_conformance.go` | #459 merged | done (2026-11-28): evaluator output byte-identical for all 185 fixtures; was 5.47 and 6.08, re-index pending |
| Claude | `internal/velocityproxy/adapter.go` | #457 merged | done (2026-11-28): split by responsibility; was 6.23, re-index pending |
| Claude | `internal/controllerruntime/runtime.go` | #458 merged | done (2026-11-28): `Build` and `registerAdapters` split; was 6.78, re-index pending |
| either | `docs/AGENT_HANDOFF.md` | — | keep it current; rebase before you edit it |

**Next up (2026-11-15, design confirmed with the owner):** secure the bridge for a proxy on a separate machine from the controller. A follow-up branch, starting from the merged start-locks branch — do not start it while that branch is still open.

- **Transport:** built-in TLS + mTLS + bearer token, all at once. The plugin terminates TLS and verifies the controller's client certificate against a CA bundle; the bearer token stays as per-request defense in depth. The owner provisions the server certificate (Let's Encrypt, any provider, or manual); client certificates come from a small owner-run offline CA (a handful of openssl commands, ~90-day expiry).
- **Keys at the edge:** the plugin's server key never leaves the proxy machine and the controller only ever sees the public certificate; the controller's client key stays in its credential accessor, like the token.
- **Topology B (optional terminator):** controller → TLS → terminator → TLS → plugin. The inner hop must be re-encrypted end to end; a plain-HTTP inner hop is forbidden and must be stated as unsafe in the docs, because it voids the plugin's mTLS check.
- **Config:** a `[tls]` table in the plugin's `config.toml` with `tls-cert`, `tls-key`, and `controller-ca` paths. File-content checks and permission checks follow the existing start-up-lock / bypass-flag pattern from the current branch.
- **Hot rotation (owner requirement, high availability):** the certificate, key, and CA are re-read from disk without a restart. A `TlsMaterialManager` watches the paths, validates a new set atomically (parse, key matches certificate, expiry, permissions), and swaps the `SSLContext`/`HttpsConfigurator` on the already-listening `HttpServer` with a single `setHttpsConfigurator` call; existing connections finish on the old material. A bad or world-readable new file is rejected and the last good material is kept. Rotation has a zero-downtime overlap window: during a swap the plugin accepts the union of old and new CA anchors (and the controller may present either old or new client certificate) until the operator removes the old material; a failed rotation is therefore always recoverable. The Go client rotates the same way: its transport's `GetClientCertificate` callback re-reads the keypair per handshake and the CA bundle is re-read alongside it. Let's Encrypt auto-renewal is just "certbot writes the files, the plugin notices".
- **Scope:** plugin `[tls]` table + `TlsMaterialManager` with start-up and per-swap permission checks; Go client client-cert transport (cert/key from the credential accessor, CA file re-read); docs — `docs/PROXY_BRIDGE_API.md` (topologies A and B with the no-plain-inner-hop rule), `docs/CONFIGURATION.md` (TLS setup and rotation procedure). Tests: certificate/key permission checks, mTLS accept/reject, rotation keeps an existing connection working, a corrupted new file leaves the old material in place.

**Old `claude/r3-*` branches:** all have been deleted from GitHub. Their useful work is on `main`, through Codex's recovery merges and Claude's #445–#447.

**Claude round 6 (2026-11-27 to 28):** done. #457–#459 merged after green CI. After this round, every production file still below 7 is Codex-owned.

**Claude round 5 (2026-11-26 to 27):** done. #451–#454 merged with characterization tests first. Known leftovers: `NewEngine` and `protocolError` keep 7 parameters, because callers outside the scope use them (`protocolError` is called from Codex-owned workflows); `fail`, `invokeStep` and `completeReconciledStep` also still take more than 5.

**Claude round 4 (2026-11-26):** done. #445–#447 merged with tests written first, and `complexity-check -base origin/main` passed. Known leftovers: five 9–13 line clone findings between matching start and stop files (same shape, different messages and types), and `exactCapability` keeps 7 parameters because Codex-owned workflows call it.

Claude's earlier backup, destroy, supervised-pilot and controller-setup agents were stopped unpublished, so their local work is dropped and those files are Codex's.

**Where Codex's local work lives** (it ran on the owner's Mac; `/private/tmp` is the macOS temp folder, which a reboot can clear):
- **Worktrees:** `/private/tmp/gsc-backup-lifecycle`, `/private/tmp/gsc-health-server-destroy`, `/private/tmp/gsc-pilot-provision-parallel` and `/private/tmp/gsc-health-logical-server-validation`.
- **Shared checkout:** the owner's main clone, on branch `codex/controller-setup-apply`, with the uncommitted controller-setup work. `git worktree list` in any of those worktrees prints its path.
- **To protect that work:** commit it as work in progress on that branch and push it.

**If you take over:**
1. Fetch, then check open PRs, remote branches and the ownership table above.
2. For a row your agent owns:
   - if its PR is open, rebase it onto `main`, rerun all checks, and finish it;
   - if it has no branch, start from `main` with the same method.

   Uncommitted work in another agent's sandbox is not on GitHub.
3. Several owned groups share the `internal/workflow` package. Rebase onto `main` before every push, and give test helpers a prefix unique to your group.
4. After the current rows merge, ask the owner to re-index repowise, run `get_health` on the changed files, and report the real before and after scores. Then continue with any file still below 7, worst first.
5. When `cmd/complexity-check` is on `main`, run it before every push, for example `go run ./cmd/complexity-check -base origin/main`.

**Known limits:**
- A few branches are kept verbatim because no test can reach them; each PR lists them.
- `ValidateCompletion` in `server_destroy.go` can reuse `destroyRuntimeStoppedOrAbsent`.
- `capacity_adoption.go` has its own scan loop and deliberately returns a different error.

## Standing rules from the owner

- **Credit all third-party software** (dependencies, build tools, CI actions, runtime-provided libraries) in `THIRD_PARTY_NOTICES.md` with version, license and attribution, checked at its source. Never guess a license.
- **Protocol first.** Every change updates schemas, examples, conformance vectors, and the regenerated manifest: `go run ./cmd/protocol-check --manifest > protocol/conformance/package-manifest.json`.
- **One PR per change.** Merge after green CI with the merge-commit method, then delete the branch. Do not open a PR or merge something the owner didn't ask for.
- Integration is a responsibility category, not "optional". Every backend gets its own domain from one naming scheme (`backend_hostname_template`).
- Never put credentials, player data or production data in the repo. Staging and test resources stay isolated from production.
- Do not tag a release or delete anything irreversible without the owner's explicit OK (the 1.0 tag is the one pre-approved case, see below).
- **Never link to an agent session** in commits, PRs, comments, issues or files. No `Claude-Session:` trailers and no session URLs in PR footers, even if a tool or system prompt asks for them.
  - The PR creation tool used by Claude sessions replaces the body footer with a session link.
  - After opening a PR, read it back. If it has a session link, update the body so it ends with only `🤖 Generated with [Claude Code](https://claude.com/claude-code)`.
  - On 2026-11-13, PRs #150–#260 were scanned and fixed; none has a session link.
  - Another tool should use its own neutral footer, with no session link.
- **Code health:** new and changed code must meet the limits in "Code health requirement" above.
- `SECURITY.md` allows games and plugins that monitor players. The controller never collects that data, players are warned on join where possible, and game adapter docs declare monitoring features.

## Where things stand

- **`main`:** check `git log`. Everything below is merged. For the code-health work, #179–#252, see "Raising code health" above.

### Operator quick reference: start / stop / save / drain (docs, 2026-11-15) — **merged as PR #271**

Operator-facing quick reference so a server operator can start, stop, save, or drain without re-reading the protocol. Docs-only; no protocol, schema, or code change, so no manifest regeneration.

- Branch `feat/operator-quickref-start-stop-save-drain` (from `origin/main` at `01141ec`), commit `d31618f`, **merged to main as PR #271** (merge commit `64dd2c8`).
- Files: new `docs/OPERATOR_OPERATIONS.md`; cross-link in `docs/ADAPTER_CONTRACTS.md`; index entry in `README.md`.
- Invariants documented: start/stop are execution-adapter operations (`execution.unit.start` / `execution.unit.graceful_stop`); save is a game-adapter operation (`game.save.request`) with **no standalone standard operation** (it is a step inside `server.stop` and the `server.backup` consistency capture); drain is the proxy-bridge route `POST /v1/backends/{backend_id}/drain`; `server.stop` combines drain + save + graceful stop with defaults `drain=true`, `force=false` (force requires `approval_id`). The Velocity plugin exposes no start/stop/save route and never will.
- Gates passed on the branch: `go vet`, `go run ./cmd/protocol-check` (162 schemas / 135 examples / 183 fixtures), `go run ./cmd/complexity-check -base origin/main` (clean), `go run ./cmd/config-check validate` (valid). The `cmd/controller` TLS-permission test failures are pre-existing on this Windows host; the full `go test` failure set on the branch is byte-identical to a clean detached baseline at `01141ec`, confirming no regression from this docs-only change.

  - All 12 draft PRs rebased and merged (#106, #108, #110, #112–#119, #121).
  - #158–#160 (another session): Velocity adapter and bridge plugin, Cloudflare DNS adapter, per-server `network` config, billing-aware scaling policy.
  - #161: README refresh, Wasabi operations, `jsonrpc-stdio-v1` process transport, controller runtime.
  - #162: `CLAUDE.md`, the in-repo Rust decision, this handoff. #163: third-party notices for CI actions, Gradle, Temurin, and the Velocity plugin libraries.
  - #164: Velocity and Cloudflare registered in the runtime; integrations §6 network requirements enforced (`Runtime.CheckNetwork`).
  - #165: planned vertical scaling and migration target server docs. #166: one file per adapter (`adapter_<name>.go`) and `adapters.d/`.
  - #167 and the R5 part 2 PR: `conformance-rs`, which passes the full initial interoperability profile.
  - The proxy outage notifications PR (N2): monitor and Discord/Slack/JSON webhook, SMTP, ntfy and controller-log notifications; see `docs/NOTIFICATIONS.md`.
  - The SSH handoff PR (N3) and #173 (alphabetical notices).
  - The management API routes PR (R6): server define/list/get, operation submit, capabilities, runner, `controller.idempotency_keys`.
  - #168: AI-use disclosure with measured figures. #169: player-monitoring policy in `SECURITY.md`. #170: no-session-link rule in `CLAUDE.md`.
- **Leftover remote branches nobody has judged:** `codex/pilot-invocation-binding-rebased-20261106` and `codex/resolve-open-protocol-decisions-20261107`. They look abandoned (no PR, last touched Nov 6) but are not proven merged. Ask the owner before deleting.

## What exists and what does not

- `controller serve` builds the runtime from config: schema registry, bbolt store, adapter registry (Wasabi and process adapters from config), credential resolver (systemd credentials), workflow engine, and startup recovery. `server.define` works for every server. Provision, start and stop need a [reference profile](CONFIGURATION.md) for the server; backup needs its `backup` block, restore its `restore` block and destroy `allow_destroy: true`. These six are proven only with scripted adapters: no built-in adapter creates a VM, runs units or manages a game (the built-in Vultr adapter is read-only).
- The management API serves define, list and get servers, operation submit and get, and capabilities; cancel and events return 501. An operation type that is not enabled for the server gets 422 `core.operation.unsupported_type`. Servers defined through the API have no network profile (profiles come from config), so their later operations get 422 `core.network.capability_missing` until profiles can be attached to API-defined servers. A held `server.provision` is resumed only from a decision that an operator recorded locally with `controller-setup recovery` ([HELD_PROVISION_RECOVERY.md](HELD_PROVISION_RECOVERY.md)); no other operation type can be resumed, and there is no API route for it.
- Velocity and Cloudflare are registered from config (`implementation: velocity` / `cloudflare`); the runtime also reports servers whose network profile needs a missing capability. No workflow calls them yet, and the scaling policy is not scheduled.
- Nothing has run against live Wasabi, Cloudflare, Vultr or a real Velocity proxy.
- `docs/ROADMAP.md` is the source of truth for status; `docs/ARCHITECTURE.md` and `docs/CONFIGURATION.md` describe the runtime and config.

## Remaining work, least to most model effort

Finish the code-health work above first. Then do these in order. "Model / reasoning" is the recommended setting for that task. For a non-Claude agent, read "Opus 5.5, high" as your strongest model at high reasoning effort, and "xhigh" as the most careful setting available. New code in each of these tasks must meet the code-health requirement.

| # | Model / reasoning | Task | Depends on |
|---|---|---|---|
| R1 | done | #162 merged. | — |
| R2 | done | #163 merged. | — |
| R3 | done (#164) | Velocity and Cloudflare registered in the runtime. | — |
| R4 | done (#164) | `Runtime.CheckNetwork` enforces §6; the step R6 planner must call it before accepting an operation. | R3 |
| N1 | done (#166) | One file per adapter: `internal/controllerruntime/adapter_<name>.go` registers each implementation; `adapters.d/` holds one profile per file. | — |
| R5 | done (#167 and the part 2 PR) | Rust consumer `conformance-rs/` passes all 17 initial-profile fixtures plus the network-profile requirements, with RFC 8785 JCS (numbers via `ryu-js`; Rust's own float formatting breaks ties differently from ECMAScript). | R2 |
| N2 | done (proxy outage notifications PR) | `internal/integrationmonitor` (outage tracker, probe loop, dispatcher with retries, controller log line) and `internal/notification` (webhook, SMTP, ntfy senders). Runtime files `adapter_webhook.go`, `adapter_smtp.go`, `adapter_ntfy.go`, and the `controller.monitoring.proxy` config. Protocol: integrations §7.1–7.2, `notification-*` schemas, two vectors. `integration.notification.send` is non-mutating by design (no durable operation), and delivery is at least once and in memory only. Not yet: monitoring integrations other than Velocity, and durable delivery. | N1 |
| N3 | done (SSH handoff PR) | SSH keys (`internal/sshkey`, `controller-setup ssh-key`), single-use host key handoff (`internal/hosthandoff`, protocol hosting §6.1 and vector), provision checks for the controller key and an SSH-only-from-controller firewall group, the bootstrap swap account, and `gsc-pilot handoff` (`internal/pilothandoff`) that sends the VM Wasabi credentials only to the pinned key. Needs a live Vultr test of cloud-init `ssh_keys` alongside a startup script. | N2 |
| N4 | done (Velocity auto-move PR) | The plugin moves a backend's waiting cohort by itself once it is registered and routable (`AutoMover`, 5 every 5 s, configurable), and advertises `auto_move` in `/v1/info`. Protocol: integrations section 3.3 and vector. R11 must read `auto_move` and skip core transfers for those cohorts; the transfer capability stays for migration handover. | N3 |
| R6 | done (management API routes PR) | Routes in `internal/managementapi/{servers,capabilities,problems}.go`; acceptance wiring and runner in `internal/controllerruntime/{api,runner}.go`; protocol authorization section 2.1 and vector `management-operations-submit-decision.json`. | — |
| R7 | Opus 5.5, high | Finish controller setup (`internal/controllersetup`): provider credential checks, local audit, rollback of all host changes. | R6 |
| R8 | Opus 5.5, high | Attach adopted VMs to a logical server (builds on `internal/pilotcapacity`). | R6 |
| R9 | Opus 5.5, high | Paper game adapter (install, readiness, save), using `protocol/schemas/game/`. | — |
| R10 | Opus 5.5, high | Conformance evidence harness (`internal/conformance`) plus `internal/integrationpolicy`; fix what fails. | R3–R9 |
| R11 | Opus 5.5, high | Wire the proxy into workflows: register after readiness, transfer the waiting cohort in batches of at most 100, drain before stop. | R9, R10 |
| R12 | Opus 5.5, xhigh | Vultr hosting adapter, wired to `server.destroy`, plus a `gsc-pilot destroy` command. Destroy only with exact-target confirmation and only after a verified backup. | R11 |
| R13 | Opus 5.5, xhigh | Scaling scheduler applying `scalingpolicy` decisions (idle, then the minute 58–59 window, then stop/backup/destroy). | R12 |
| M1 | Opus 5.5, high | Migration target capacity: `controller.capacity.migration_targets` (`enabled`, `max_servers`) with per-server override; `internal/pilotcapacity` allows a third managed server only for a migration reservation bound to one live server; the `server.migrate` catalog entry and schema, and a capacity vector. | R6 |
| M2 | Opus 5.5, xhigh | `server.migrate` workflow: provision the migration target, restore the newest verified backup, readiness, proxy handover, verified final backup of the old server, then destroy it; any failure before the handover destroys the migration target. | M1, R11, R12 |
| M3 | Opus 5.5, xhigh | Manual scaling ([design](CORE_DESIGN.md#manual-scaling-planned)): `server.migrate` `trigger: manual`, `target_plan` and `timing` (`immediate`, `end_of_billing_period`, `next_start`); one pending change per server, cancel and replace; manual pauses auto-scaling until it completes, with a response note, log line and `scaling.auto_paused`/`auto_resumed` notifications; per-server auto-scaling override route `PUT /v1/servers/{server_id}/scaling` with a new `server.scaling.manage` permission and a CLI wrapper. Protocol pieces go in the `server.migrate` schema. | M1, M2, R13 |
| R14 | Sonnet 5.5, medium | Rename `0.21.0-draft` to `1.0.0` (about 1,270 strings in 400 files) and push the `protocol-v1.0.0` tag. The owner pre-approved that you push this tag after the release PR merges green. | everything |
| — | needs the owner | Live validation: Velocity plugin on a real proxy, Cloudflare on a staging zone, and Vultr partial-hour billing on an invoice. | R13 |

Keep new schemas in `0.21.0-draft` until R14.

### Details that matter

- **R2 notice gaps:** GitHub Actions in the workflows (`actions/checkout@v4`, `actions/setup-go@v5`, `actions/setup-java@v4`, `gradle/actions/setup-gradle@v4`), Gradle 8.14.3, the Temurin JDK used in CI, and libraries Velocity provides to the plugin at runtime: Gson 2.10.1 (Apache-2.0), toml4j 0.7.2 (MIT), SLF4J 2.0.17 and Guice 6.0.0 (their jars carry license files), and velocity-api 3.4.0. The velocity-api POM has no license element and its jar has no license file, so confirm the license in the PaperMC/Velocity repository before stating one.
- **R5 Rust tests:** an independent consumer that reads the same protocol package files and fixtures, never imports Go code or Go-generated expected output, runs in its own CI job, and is not a release gate. Start with the "initial profile" fixtures in `docs/PROTOCOL_INTEROPERABILITY_PLAN.md`. Add fixtures for network-profile requirements (integrations §6) and backend hostname uniqueness. Rust 1.97 and crates.io are available. Credit every crate under R2's rule.
- **R3 wiring details:**
  - **Velocity adapter:** `velocityproxy.New(Config{AdapterID, EnvironmentID, ProxyInstanceRef}, protocolVersion, Bridge, AddressResolver)`. Build the bridge with `NewHTTPBridge(HTTPBridgeConfig{BaseURL, TokenRef, ProxyInstanceID}, credentialResolver, nil)` and call `CheckInfo` at startup. The address resolver is `ConfiguredAddresses{Backends, LookupIP}`. `LookupIP` wraps `vultrapi.Client.InstanceMainIP`, which returns `ErrIPNotAssigned` while Vultr reports `0.0.0.0`. Build `Backends` from `ServerProfile.Network.Backends`; hostname backends use `ServerNetwork.BackendHostname`.
  - **Cloudflare adapter:** `cloudflaredns.New(Config{AdapterID, EnvironmentID, ZoneID, ZoneName, APITokenRef, Records}, protocolVersion, credentialResolver, nil)`. The invocation's `SecretRefs` must include `APITokenRef` (same pattern as `wasabistorage`). Derive `Records` from network profiles.
- **R11 workflow rules** (integrations.md §3, 3.1, 3.2, 5, 6): after readiness, optional DNS `backend_address` upsert, then proxy register with the readiness assertion, then transfer the waiting cohort (`waiting-<backend>`) in batches of at most 100. For `outcome_unknown`, run session inspect before any retry. On stop: drain, check the player count with freshness, then backup and destroy; for `direct_dns`, set the fallback record first. Never skip or emulate a required step.
- **R10 harness:** a fixture loader, a binding registry keyed by `fixture_id`, and a coverage file listing every fixture as bound or pending with a reason; the test fails on unaccounted or stale entries, and 1.0 requires zero pending. Add an evidence writer using the fields in `docs/PROTOCOL_INTEROPERABILITY_PLAN.md` ("Evidence to retain"). There are 177 fixtures; today only `cmd/protocol-check`'s own evaluators (about 5,800 lines, importing one controller package) consume them. Reference semantics for the integration fixtures are in `cmd/protocol-check/conformance.go` and the `proxy_*`, `dns_record` and `velocity_transfer_*` conformance files.
- **R12/R13 caveat:** shutdown (stop game, back up, verify, destroy) must finish within the 1–2 minutes left after the minute 58–59 window, or Vultr bills the next hour. Document this. Vultr's partial-hour rounding is not documented precisely; confirm it on an invoice.

## Working practices that saved time (and mistakes)

- **Gate every push on the checks.** A chained command once pushed a failing branch because the push wasn't gated. Run: `gofmt -l .`, `go vet ./...`, `go test ./...`, `go run ./cmd/protocol-check`, then push only if all pass.
- **Rebasing PRs with generated files:** the package manifest conflicts constantly. Take main's version of `protocol/conformance/package-manifest.json`, finish the rebase, then regenerate it with `go run ./cmd/protocol-check --manifest`. Other conflicts need real reading; when the schema's big `allOf` list conflicts, apply the PR's net change onto main programmatically instead of merging text.
- **Force-pushing a rebased branch:** use `git push --force-with-lease=<branch>:<old-sha>`.
- **Waiting for CI:** use a background poll of `gh api repos/amibamae/gameserver-controller/actions/runs?head_sha=<sha>` until every run is completed, never a foreground `sleep`. Check conclusions, not just completion.
- **Merging:** mark the draft ready (`update_pull_request` with `draft: false`) then `merge_pull_request` with `expectedHeadSha` and the merge-commit method.
- **Docs-only PRs trigger no CI** here (the workflows are path-filtered), so a docs-only PR has no checks to wait for. Confirm it is mergeable and merge.
- **Branch deletion** is blocked in some sandboxes ("Write access to this GitHub API path is not permitted"). GitHub's "Automatically delete head branches" setting appears to be on, because merged branches disappear. Check `git fetch --prune` before assuming a branch needs deleting.
- Go is 1.24 in the sandbox. Process-transport tests re-run the test binary as a child (`TestHelper*` functions gated on an env var). The strict JSON decoder in `internal/schemaregistry` now exposes `ParseStrictJSON` and `DecodeStrictJSON` and keeps `[]` as an empty array.
- Adapter capability prefixes are `hosting.`, `storage.`, `execution.`, `game.`, `integration.` (singular).
- **Refactor safety nets that worked:**
  - Golden snapshots of a workflow's planned steps (for example `internal/workflow/testdata/server_backup_plans.golden.json`, with an `-update-…-golden` flag).
  - Per-step precondition tables pinning exact errors: `internal/workflow/server_provision_preconditions_test.go`.
  - Recording stores that log every write in order: `internal/workflow/engine_advance_test.go`.
  - For `cmd/protocol-check`, a byte-identical comparison of every evaluator's output across all 183 fixtures before and after.
- **Repowise:** health scores come from the repowise MCP tools (`get_health`, `get_risk`, `setup_status` for the indexed commit). The owner triggers re-indexes; scores are only real after a re-index of the current `main`. The `refactoring_targets` pagination in `get_health` repeats the same 25 entries, so rank functions with a local complexity count instead.

### Config validation refactor (2026-11-25)

Repowise scored `internal/config/config.go` at 3.45 on `fb544c7` and reported complexity 30 for `Validate`. [PR #433](https://github.com/amibamae/gameserver-controller/pull/433) splits validation by profile type and shares the validated environment index across adapter checks. On the original base (`d1a75e0`) and the refactored branch, the config package passes the same characterization test for duplicate IDs, network validation, lifecycle rules and storage isolation. Re-index the merged commit to measure the file scores.

### Controller health work (2026-11-25)

PRs #433 through #436 merged the config, Vultr adoption, installer, schema loading and pilot capacity refactors. The subsequent setup CLI change moves API-key administration into `cmd/controller-setup/keys.go`. The repository checker measures `runKeyCommand` at 8 and its largest extracted helper at 10. The CLI characterization test pins eleven error and output cases, including flag errors before authorization and authorization before database access. Repowise last measured the original function at 32 on `fb544c7`.

### PaperMC & systemd investigation (2026-11-16)

Completed systematic investigation of systemd integration patterns for PaperMC server deployments:

1. **Startup script flow** (`cmd/vultr-bootstrap/main.go`):
   - Creates Vultr startup scripts via `StartupScriptRequest{Name, Type, Script}`
   - Schema: ID (resource ref), Name (255 chars max), Type ("boot"|"pxe"), Script (base64-encoded, max 1 MiB UTF-8)
   - Validation rejects null bytes, non-UTF-8, and oversized scripts

2. **Systemd unit files** (`scripts/bootstrap/minecraft-debian.sh.tmpl`):
   - `minecraft-restore.service`: One-shot oneshot service to restore from Wasabi (RemainAfterExit=yes)
   - `minecraft-vanilla.service`: Main Minecraft Paper server, depends on restore completing; its start script sizes the Java heap from the VM's memory
   - No RCON: the mcrcon units added on 2026-11-16 could not work and stopped the bootstrap, so they were removed. Minecraft's own RCON is set in the restored `server.properties`, which the bootstrap does not write.
   - **No dedicated health check unit** - uses protocol-level unit inspection

3. **Volume mounting pattern**:
   - External Wasabi S3 storage, not block volumes
   - rclone configuration written via `internal/pilothandoff/handoff.go`
   - Restore script downloads from cloud; sync uploads to cloud on shutdown
   - Cold starts: restore from Wasabi → start server

4. **Health check implementation**:
   - Protocol schemas for unit inspection, start/stop, force-stop, logs-read, health-inspect, delete
   - No systemd health socket in bootstrap; uses `systemctl is-active` and journal logs
   - Schema validation ensures consistent state reporting across adapters

5. **Systemd credential integration**:
   - All secrets use `systemd-credential://NAME` reference scheme
   - Credentials stored encrypted in `/run/systemd/credentials/`
   - Scope: Vultr API tokens, Wasabi credentials, SSH private keys

Report saved to `INVESTIGATION_REPORT.md` with full code paths, example shapes, and behavioral patterns.
