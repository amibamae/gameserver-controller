# Development Roadmap

**Status:** Planning document. The phases are ordered to reduce production risk; dates are not commitments.

## Current focus: product readiness and competitive usefulness

**Priorities set on 2026-11-27; status updated on 2026-12-17.** The primary product is a self-hosted, provider-independent controller for persistent game worlds on cost-aware, disposable infrastructure. Its value must be demonstrated by a working reference deployment, recoverable world data, measurable operational benefits and understandable code, rather than the number of schemas, adapters, tests or merged pull requests.

This section sets priorities across the existing phases; it does not replace their checklists, declare unfinished work complete, change protocol contracts or freeze other authorized development. The cloud reference deployment remains Go + bbolt + systemd, Vultr, Wasabi, Paper and Velocity. My [first Minecraft rehearsal](MINECRAFT_STAGING.md) uses existing Proxmox compute and Wasabi storage instead of billable cloud compute. Advanced reliability and portability work remains on the roadmap, with optional integrations and independent clients rather than mandatory infrastructure.

### My use cases and personal production readiness

My first measure of success is safe, routine operation of my production Minecraft network. Public adoption and broader competitive maturity follow rather than precede personal production readiness. Preserve the existing always-available proxy/lobby, Java and Bedrock compatibility, and configured voice chat. Introduce the controller through read-only inspection, isolated staging, supervised production operations, and individually verified automation. Keep a manual recovery and rollback path; automatic production destruction remains disabled pending separate authorization.

My longer-term deployment goal is to consolidate my Minecraft network onto self-hosted Proxmox VE if the available hardware, connectivity, reliability and total operating cost can support the workload. This is a personal deployment preference, not a change to the product's supported hosting model: Vultr remains a first-class standalone hosting option for users without local server hardware, as well as for hybrid deployments and optional fallback. A cloud-only user must be able to provision, run, recover, back up and safely retire game servers without installing Proxmox, a LAN wake agent or any other on-premises infrastructure. Begin with isolated local minigames, then migrate persistent worlds and, where appropriate, the proxy, lobby and controller through individually approved and reversible cutovers. Keep Wasabi as the off-site authoritative backup and artifact store and retain Vultr as an optional fallback; moving compute locally must not make the only backup dependent on the same physical host. If the main Proxmox host is allowed to power down, the public entry point or wake endpoint, controller functions needed to request wake, and trusted wake mechanism must remain reachable independently (for example, on a small always-on local node or minimal external service). Full local consolidation and whole-host shutdown are alternative deployment choices when those functions cannot be separated. No automatic migration, failover or production shutdown is authorized by this roadmap.

Two workload classes must share the existing lifecycle and adapter contracts:

- **Persistent worlds:** survival, creative or other durable game state. Retain authoritative world identity and lineage, verified backups, configurable periodic backup and rollback retention, safe restoration and exact-target cleanup gates.
- **On-demand minigame sessions:** start a server or arena from a reviewed, versioned template when players request a game; use immutable maps and release artifacts stored in Wasabi, fresh readiness, bounded queues, explicit match completion and safe return to the lobby. Scale to zero when there are no active matches or waiting players, subject to configurable idle grace and capacity policies. Classify state explicitly: disposable arena state may be reset only under an approved lifecycle policy; player progress, statistics, rewards and other authoritative data must be durably persisted and verified before cleanup. Unknown or uncertain state fails closed. Do not bypass existing destruction safeguards; define any stateless cleanup policy protocol-first and independently test it before enabling it.

### Linux AMD64 and ARM64 portability

Keep one Go implementation and one protocol. Develop on the available machine and validate Linux AMD64 and ARM64 natively using the existing Go CI workflow on standard GitHub-hosted Ubuntu runners. Retain the existing AMD64 check and run native ARM64 dependency verification, builds, package tests, race detection, vet and configuration/policy checks. Keep architecture-neutral checks on the existing job. Do not introduce a separate build system, mandatory hardware, paid infrastructure or an ARM64-specific feature branch of the product. Check CI results before claiming compatibility; never suppress a platform failure to make a check pass.

For future releases, build the same reviewed source for both targets, verify the target architecture and test the actual binary on the intended OS. A small isolated 64-bit ARM Linux test host (for example, a Raspberry Pi) is optional for development and useful before production ARM deployment to validate storage latency and durability, memory/thermal limits, systemd service recovery, networking and power-loss behavior. Use synthetic data and non-production credentials. Any future HA qualification remains subject to existing ADR 0006 fencing, quorum, restore and fault-injection requirements; native ARM64 CI alone does not establish HA readiness. Do not change stable-protocol release criteria or defer the reference lifecycle for unrelated portability work. No new provider, runtime dependency, or architecture-specific protocol is needed.

### P0: Finish and prove the reference lifecycle

**Offline milestone (merged 2026-12-17):** [#683](https://github.com/amibamae/gameserver-controller/pull/683), including [#684](https://github.com/amibamae/gameserver-controller/pull/684), [#688](https://github.com/amibamae/gameserver-controller/pull/688) and [#691](https://github.com/amibamae/gameserver-controller/pull/691), proves the staging-only `server.provision` path with an exact `restore_backup_id`, one simulated fresh create, restoration before unit start, concurrent-join exclusion, lost-response recovery and continuation of interrupted post-create reads without repeating mutations. The offline harness uses a real Velocity process and the normal controller Build path, management HTTP handler, durable store and runner. Hostname join, `/gsc server survival` and opt-in `/server survival` passed with synthetic clients, exact backup and generation evidence, readiness and fresh proxy ping, and transfer limited to the original waiting connections. The [merge-commit Go CI](https://github.com/amibamae/gameserver-controller/actions/runs/50029686948) and [Velocity CI](https://github.com/amibamae/gameserver-controller/actions/runs/50029687123) passed on Linux AMD64 and ARM64, with the route tests in normal and race modes. The caller is test-only, not shipped bridge behavior; hosting, storage, execution and Paper are scripted. This is not live provider evidence or a controller CLI launch test.

**Next proof:** Implement and verify the deployable Velocity wake caller through the existing management operation and acceptance contract, then run the authorized isolated reference rehearsal using real Vultr and Wasabi, Paper readiness, pinned SSH handoff, durable world markers, independent backup restore and fresh routing evidence. Concurrent joins share a wake, not separate accepted operations; reconcile lost create replies rather than creating again. Vultr must not rely on paid standby VMs. Treat Proxmox start of an exact retained guest as a separate test, not as evidence of cloud wake. Keep the always-on lobby out of managed backend cleanup. Automatic retirement remains gated by #555.

**Player lifecycle acceptance tests:** The offline cold-wake transfer milestone above is complete; remaining entry-route, continuity and retirement scenarios and isolated provider rehearsals are still open. Use the
[Minecraft wake UX cases](MINECRAFT_WAKE_UX.md) and report these separately:

- [ ] **Join during idle retirement.** Exercise a join before shutdown commits
  and after it has passed the safe stop point. Keep the verified backend
  available if retirement can be cancelled safely; otherwise hold the new
  request in the lobby until the previous backend is reconciled. Never
  transfer to a draining backend or create overlapping world writers.
- [ ] **Wake again after retirement.** Place a durable in-world marker and
  change inventory, save, and independently restore-check the exact backup.
  Retire only the authorized staging VM and confirm it is gone. On the next
  wake, prove one fresh VM loads that verified version and preserves both
  changes before transfer. Do not enable automatic production destruction.
- [ ] **Lobby continuity and bounded retries.** Keep the lobby available if
  GSC is unavailable or the provider is down. With the normal controller and
  a scripted provider, drive a hostname join and a switch command into the
  same cold world. Separately prove a command-only world never wakes on
  join. Repeated requests share one durable operation; an uncertain create
  is reconciled, not retried as a new create. Assert a
  useful player message, no fabricated ETA, and no wrong-world transfer.
- [ ] **Java and Bedrock entry-route parity.** Test direct Java hostnames
  first, Java SRV separately, and Bedrock as distinct ingress paths, including
  direct and console friend-list entry where supported. Run Geyser and
  Floodgate on the always-on Velocity proxy; Java and Bedrock players use
  the same lobby and Paper game backends. While the backend is offline,
  prove both editions can reach the lobby and share a single wake for the
  same world. Verify Bedrock authentication and the transfer to the same
  restored Paper world as Java. If a route doesn't convey a reliable
  configured hostname, send the player to the lobby and use the configured
  server command rather than guessing the destination. Use staging
  credentials and don't expose forwarding keys or backend ports.

- [ ] Connect the real hosting, storage, execution, game and integration adapters to the durable runtime and management operations for provision, start, stop, backup, restore and authorized destruction. Reuse existing implementations and in-progress work; distinguish runtime registration from actual workflow integration.
- [ ] Ensure durably accepted operations cannot be stranded by queue saturation or worker failure. Reconcile waiting and ambiguous outcomes automatically with bounded backoff, resource locking, restart recovery and observable errors. Preserve authorized operator intervention.
- [ ] Demonstrate the complete reference lifecycle on isolated resources: player joins the lobby; create the exact VM; secure bootstrap and pinned SSH handoff; restore the authoritative world; start Paper; establish fresh readiness and route players; recover a Paper crash on the same healthy VM; safely drain and stop; save and independently verify a fresh backup; destroy only the exact authorized staging VM; confirm provider absence; recreate and restore the latest world.
- [ ] Verify world integrity, inventories and progress after restoration; bind backup proof to the correct world, environment, instance and data generation. Prevent stale-world overwrite, unsafe concurrent writers and destructive cleanup after failed or uncertain verification. Keep production destruction disabled and preserve configurable backup/rollback retention.
- [ ] Exercise real failure paths in isolation: lost provider responses, duplicate requests, controller crashes around side effects, queue saturation, stale readiness, SSH and provider outages, corrupted or incomplete backups, disk exhaustion, players joining during shutdown and uncertain destruction. Test fakes must never be production adapters; use the existing [test harness rules](TEST_HARNESSES.md).
- [ ] Run **more than 30,000 automated lifecycle test cycles** across pre- and post-Protocol 1.0.0. Continue regression runs after the protocol release and add the complete lobby-triggered, idle-retirement and next-wake path as those features land. Use existing CI and scripted adapters with a controllable clock for volume, then run a smaller number of private Minecraft bot rehearsals on disposable Proxmox guests and explicitly approved, capped Vultr + Wasabi staging.
  - Next implementation step: a deterministic, seeded, bounded and resumable offline trial runner over the existing controller and scripted adapters. Ramp from small smoke batches to longer runs after measuring throughput and resource use. Keep routine CI small; use a separate long-run command on a dedicated Linux test host, with Windows runs reported separately and Linux-only skips never counted as passes. Preserve seeds, attempts, safe refusals and failures. The harness and 30,000-cycle target remain unproven.
  - Have a bot join Velocity, verify transfer to the correct Paper world, and create a durable in-world marker. Cover leaving during provisioning and after transfer, remaining online past idle and billing cutoffs, concurrent joins, and returning just before deletion. Assert one VM, no delete while occupied or while demand is unknown, and that the next cold start restores the marker from the exact verified backup.
  - Inject controller restarts, lost Create/Delete replies, failed or corrupt backup readback, failed restore boot, and billing cutoff expiry. Check [the pre-delete restore check](CORE_DESIGN.md#boot-test-the-retirement-backup-before-deletion), the exact instance and generation, and preservation of the previous known-good backup. Expected safe holds count as passing fault scenarios, not successful player starts.
  - Count complete lifecycle cycles, not reconnects or assertions. Report modes (scripted, Proxmox, Vultr) and outcomes separately, with build, scenario, start latency and failure reason. The cumulative test target is not a protocol release gate, a 99.99% production claim, or evidence of 11-nines object or world durability. Wrongful deletion, duplicate VM creation or loss of the last known-good backup fails the affected path regardless of the count.
  - Treat **99.99% live cold-start success** as a target, not a release claim. Before measuring, publish the supported deployment, observation window, eligibility rules and join-time limit. Count each eligible cold start once, from lobby demand to the player joining the correct restored world within that limit without manual intervention. Include timeouts, wrong-world joins and manual rescues as failures; report the observed rate, denominator and a one-sided confidence bound. Measure lobby uptime separately. About 30,000 zero-failure trials would support a 99.99% lower bound at 95% confidence only if the live trials were independent and representative. Do not pool scripted results with live results or ignore correlated outages.
  - After scripted tests and a small live pilot pass, optionally run a separate **30,000-cycle Proxmox soak** with synthetic worlds and disposable guests. Ramp up under host-load and concurrency limits; preserve failures and vary job timing, controller restarts, and world sizes rather than counting identical loops as independent evidence. This qualifies only the observed Proxmox setup; report Vultr evidence separately.
- [ ] Stabilize maintainability: audit duplicated or unnecessary abstractions, stale implementation reports and committed build outputs; prefer focused behavior-preserving changes with characterization tests and independent review. Preserve existing safety invariants, protocol-first discipline and code-health rules.
- [ ] Prepare a reproducible alpha candidate with installation instructions, versioned build artifacts, documented limitations and evidence of staging recovery. Independent review and authorized live verification are required before making production-readiness claims.

### P1: Make the controller usable

- [ ] Demonstrate an on-demand minigame reference path after the core lifecycle is usable: create or start from a versioned template, queue and route players only when ready, distinguish an empty lobby from an active or reserved match, persist required results, return players to the lobby, and safely clean up exact session resources. Test simultaneous requests, failed startup, controller recovery, mid-match disconnects, and players joining during drain. Bound concurrency, session creation rates, resource quotas and costs. Do not build a general-purpose matchmaking platform as a prerequisite.
- [ ] Complete the operator-facing management API, CLI setup, configuration validation, diagnostics and operation progress (including cold-start progress and actionable failure reasons).
- [ ] Evaluate maintenance lockout, scheduled backups and maintenance, scoped player/delegated administration and a secure remote console. Use Wasabi object storage for persistent world data, backups and versioned deployment artifacts; prefer verified, authorized object transfers and reviewed bootstrap or configuration workflows over a separate remote file manager. SFTP is not a product requirement. Retain pinned SSH for secure host handoff and remote execution. Keep an independent panel or Discord command client optional, with least-privilege authorization.
- [ ] Improve deployment templates, installation reproducibility, and documentation for an independent operator to deploy without AI assistance. Review privacy and consent for any player-related controls or metrics.
- [ ] After the complete reference lifecycle and stable protocol implementation gate, prioritize compatible, zero-user-visible-downtime controller upgrades and an opt-in verified GitHub release updater as standalone reliability work, before advanced HA implementation. See [controller resilience and self-maintenance](#controller-resilience-and-self-maintenance-future). Preserve ordinary manual installation and updates.

### P2: Demonstrate operational and economic value

- [ ] Prioritize Proxmox VE as an additional optional hosting/execution target for my home infrastructure, alongside the existing cloud reference path. Reuse hosting and execution contracts: scoped API credentials, exact guest identity, template-based VM/container creation or start, readiness, graceful stop and reconciliation of asynchronous tasks. Do not require Proxmox for Vultr deployments or remove other provider candidates. Maintain and independently verify cloud-only, local-only and hybrid deployment paths through the same lifecycle contracts; provider choice must not weaken world protection or make either hosting adapter mandatory for the other.
  - [#660](https://github.com/amibamae/gameserver-controller/pull/660) provides supervised, read-only attachment evidence for an existing staging guest. It does not activate or route that guest. Next adapter slice: inspect, start, gracefully stop and reconcile the exact enrolled VM with scripted tests and opt-in retained identity, before fresh provisioning and isolated Wasabi restore. Full Proxmox hosting support and the #555 rehearsal gate remain open.
- [ ] **Connect replacement backends to a private game network.** After the initial Proxmox adapter slice, first prove that an isolated Paper guest can serve behind the public Velocity proxy over an operator-managed WireGuard tunnel without publishing the guest's address or opening inbound game ports at home. Verify Java, Bedrock through Geyser, and voice chat if enabled; allow only required game traffic, never access to the management network, and keep players in the lobby if private readiness fails.
  - If repeated guest replacement makes manual peer setup burdensome, add opt-in WireGuard peer enrollment over authenticated SSH. Verify the SSH host identity against trusted provisioning evidence before exchanging only public keys. Generate each private key on its own peer; never inject, export, log, or bake it into a template. Bind the guest public key and exact tunnel address to the current guest identity and generation. Reconcile retries without duplicate peers; revoke obsolete peers on replacement or retirement. Verify wrong-host rejection, restart recovery, revocation, and isolation with synthetic fixtures before a separately approved rehearsal. This is optional, does not change Protocol 1.0.0, and does not ungate #555.
- [ ] Support two separate opt-in idle policies: cloud billing-aware release of explicitly authorized disposable instances (a stopped Vultr instance remains billable; see [Vultr billing](https://docs.vultr.com/support/platform/billing/are-stopped-instances-still-billed-on-vultr)), and local guest shutdown to reclaim CPU/RAM. For dedicated, explicitly enrolled Proxmox nodes, evaluate optional whole-host power management with a separate always-available controller or trusted LAN wake agent and supported Wake-on-LAN or out-of-band management (see [Proxmox node management](https://pve.proxmox.com/pve-docs/pvenode.1.html)). Require verified absence of active matches, waiting demand, unrelated or protected guests, pending writes, backups and maintenance; protect against new demand racing shutdown; preserve manual override, secure connectivity, boot/reconciliation checks, minimum on/off times and safe failure. Never shut down a shared or general-purpose workstation automatically. Keep the host running if safety or wake capability is uncertain.
- [ ] Establish a Proxmox migration readiness gate using representative concurrent survival, lobby, proxy and minigame workloads: measure peak and sustained CPU (including per-core saturation), memory and swap, disk latency and free capacity, network throughput and player latency, Paper tick performance, backup/restore impact, thermal and power behavior, and recovery after host or internet failure. Reserve capacity for the hypervisor and recovery operations; prevent minigames from starving persistent worlds with quotas and admission control. Verify public connectivity for Java TCP, Bedrock UDP and configured voice chat, firewall isolation, home internet availability and exposure to denial-of-service, and assess UPS and off-site recovery needs. Compare measured total cost and service quality with the current cloud deployment. Proceed only when I approve the measured capacity and recovery results; retain a tested rollback and prevent simultaneous authoritative world writers during migration or fallback.
- [ ] Measure physical host power at idle, under load and after guest or host shutdown, plus wake latency and availability. Cloud compute costs include provisioning, backup, cleanup and billing increments; storage, proxy and networking may still incur charges. Report measured savings instead of promising zero cost or zero watts.
- [ ] Measure idle CPU and memory, database growth, boot/restore/readiness time, player wait, backup and verification duration, network/disk usage, recovery time and billed VM hours. Compare total operating cost against fixed-price hosting for representative workloads; distinguish measurements from estimates.
- [ ] Evaluate actual session-cost accounting, configurable spending limits and alerts, and billing-aware shutdown using documented provider behavior. Do not let cost optimization bypass data safety or active-player protections.
- [ ] Evaluate optional scheduled prewarming and idle grace policies to reduce cold starts; disclose the cost tradeoff and keep scale-to-zero available.
- [ ] Evaluate incremental/deduplicated backups and direct VM-to-object-storage transfers with independent verification. Prefer mature tools where compatible with world lineage, authorization and restore guarantees. Use the [backup storage cost and migration guide](BACKUP_STORAGE_OPERATIONS.md) for operator estimates and provider qualification.

### P3: Expand through justified optional integrations

- Evaluate a second real hosting provider and game implementation after the reference path provides a credible baseline; use the existing adapter contracts rather than duplicating orchestration.
- Evaluate LinuxGSM, existing Minecraft container tooling, backup tools such as Restic, and infrastructure-as-code integrations where they reduce implementation and maintenance cost. Adoption requires license/security review and the same save, readiness, recovery and restore guarantees as native adapters.
- Keep VictoriaLogs, Homelable, external panels, Discord clients, container execution and other deployment choices optional. Failure or absence of an optional integration must not prevent core operation.
- After stable Protocol 1.0.0 and the reference lifecycle, let Minecraft players opt in through the Velocity plugin to forwarding their own unredacted log data to VictoriaLogs; everyone else stays redacted and chat is never forwarded. Other games decide separately. See [ADR 0007](decisions/0007-player-log-consent.md).
- Evaluate region/latency/cost-aware placement, vertical and horizontal scaling, warm pools and advanced availability profiles against measured demand. The existing scaling and reliability decisions remain in place; they are not prerequisites for a usable standalone controller. See [ADR 0006](decisions/0006-optional-ha-and-reliability-tiers.md). Availability and world-durability targets are objectives, not demonstrated guarantees. Preserve self-managed PostgreSQL HA as a first-class path to every applicable reliability tier, including selected 99.9999% read/status services. Evaluate Cloudflare Durable Objects only as an optional managed transactional authority alternative or independent hybrid enhancement where measured benefit justifies it. Use one authoritative store per cell, never require both stores for routine mutations, and do not promote stale projections or automatically fail over between stores. Durable Objects are not a prerequisite for any reliability tier, Protocol 1.0.0 or the reference lifecycle; no implementation or deployment is authorized by this roadmap entry.

### Pre-HA reliability and optional infrastructure redundancy

Complete the reference lifecycle and stable protocol implementation gate first. Reuse existing safety requirements and test infrastructure; audit what already exists before adding tasks. The following work is planned, not implemented, and is not a new Protocol 1.0 release gate. See [ADR 0006, Section 4G](decisions/0006-optional-ha-and-reliability-tiers.md#g-optional-infrastructure-redundancy).

- [ ] Harden the standalone controller before adding distributed stores: durable due-work recovery, bounded retries and concurrency, backpressure and fair scheduling, dependency isolation, meaningful watchdog/readiness checks with bounded restart recovery, disk/memory/transaction limits, verified controller-state backups and compatible upgrade/rollback. Separate scoped read, acceptance, dispatch, workflow completion and gameplay SLIs. Test fault recovery and sustained load; require independent observations before availability claims.
- [ ] Define and exercise the minimum transactional store semantics against bbolt before introducing PostgreSQL or Durable Objects: atomic acceptance/idempotency/locks, compare-and-swap, durable ownership epochs and recovery, exact-version compatibility and anti-rewind. Use existing conformance harnesses; introduce shared abstractions only for demonstrated needs. Prepare independently served, authorization- and freshness-bounded historical/status reads without requiring another database.
- [ ] Generalize the existing Wasabi adapter's reusable S3 implementation while preserving its secure provider profile. Support explicitly configured and verified S3-compatible endpoints, including self-hosted object storage, so local-only and cloud-only deployments do not require each other. Prove actual compatibility with required capabilities, checksums, immutable versions and isolation before advertising support. Do not assume all S3 APIs provide identical guarantees.
- [ ] Add opt-in multi-provider storage policies, including primary/fallback, independently verified replication and local-primary/off-site recovery. Gate normal persistent-world provision/start/stop/restore and destructive operations on current evidence that the configured required storage and protection policy can be satisfied. A mandatory provider outage blocks affected transitions; a preapproved alternative may satisfy policy only with verified authoritative generation and replica evidence. Keep healthy games running when safe, preserve local state on failure, never destroy after failed verification, and retain a separate safety/emergency shutdown procedure. Track off-site backup age, configurable RPO, retention and restore drills; nine-hour scheduled backups are a target, not a guaranteed maximum loss window. Back up controller metadata and recovery material independently too.
- [ ] Support independently optional proxy pools, lobby pools and redundant ingress. Register exact ready backends across healthy Velocity instances; provide consistent authentication, configuration, deduplicated wake requests, readiness-based routing, bounded session handling, graceful drains and authorized replacement. Evaluate DNS failover and TCP/UDP load balancing (such as NGINX stream) with independent health checks and redundant ingress. Test Java, Geyser/Floodgate Bedrock, voice chat and plugin behavior; reconnects may be necessary.
- [ ] Extend the existing [direct DNS design](NO_PROXY_DNS_HANDOFF.md) as an optional fallback when every proxy is unavailable, using independently reachable authenticated lobby instances and only verified, securely authenticated direct-join endpoints. Never expose offline-mode Velocity-forwarded Paper directly. Preserve exact readiness, identity, whitelist, firewall and permissions; if safe direct mode requires restart, apply storage/lifecycle gates and approvals. If authentication, identity or readiness cannot be established, keep players on a safe lobby/status path or refuse admission. DNS does not transfer existing sessions; verify cutover and failback under caching and ambiguous responses.
- [ ] Support optional physical-site/cloud disaster recovery with independent controller authority, recovery catalog, object copies, secrets, proxy/lobby capacity and ingress. Allow cold/warm/hot standby profiles and explicit cost limits. Require fenced transfer of controller/resource/game-writer ownership, authoritative world lineage and verified recovery state before activating a replacement VM; a missed heartbeat is not proof the physical site stopped. Test full-site loss and partitions, preserve RPO/RTO disclosures and require explicit opt-in/authorization before billable or destructive actions.

Each redundancy feature is independently selectable; no mandatory cloud provider, second storage service, load balancer, proxy/lobby pool or cloud standby for basic installations. Physical-only, cloud-only and hybrid designs must satisfy the same safety invariants. PostgreSQL and Durable Objects are optional control-plane choices, not prerequisites for redundant game ingress or S3 storage.

### Competitive review and scope discipline

The next comparison should answer one concrete question: can a cloud-only operator keep the lobby online without paying for a standby backend, then prove the right world survives a cold start and safe retirement? Prioritize evidence for that journey over feature parity. Keep Proxmox and Windows portability optional and report their evidence separately.

Maintain a source-backed feature-gap assessment as part of roadmap review. Useful references include [Impulse](https://github.com/Arson-Club/Impulse) and [lazymc](https://github.com/timvisee/lazymc) for wake-on-demand and player experience; [MineCloud](https://github.com/VeriorPies/MineCloud) and [exaroton](https://exaroton.com/) for on-demand hosting and delegated controls; [Pterodactyl](https://pterodactyl.io/) and [Pelican](https://pelican.dev/) for operator experience; [Agones](https://agones.dev/) for allocation and scaling; [LinuxGSM](https://linuxgsm.com/), [Restic](https://restic.net/) and [Temporal](https://temporal.io/) for reusable components and implementation patterns. Review other alternatives as relevant.

For each proposed feature, establish the user problem, current GSC status, evidence of a gap, safety and licensing implications, maintenance cost and a simpler alternative. Choose native implementation, optional adapter/client, external tooling, deferral or rejection. Do not treat feature parity as a release gate or infer that a competitor lacks undocumented safety mechanisms.

**Simple by default, sophisticated when necessary.** Treat unnecessary
complexity as a product and maintenance defect. Apply the following criteria
to new features and to reviews of existing abstractions:

- Identify a concrete user or operational need, measurable benefit and the simplest safe alternative. Prefer reuse, focused implementations or deferral over speculative infrastructure. Optionality alone is not justification to build a feature.
- Keep the standalone path first-class: no mandatory PostgreSQL, Cloudflare Durable Objects, clustering, Kubernetes, external monitoring or additional hosting providers. Advanced availability, scaling, integrations and power-user options must be explicitly enabled, independently configurable where applicable, documented and testable.
- Verify baseline installation, startup, upgrades, core workflows and recovery without optional features or their dependencies. Test each enabled feature's behavior and relevant failure/isolation paths; absence or outage of a nonessential integration must not prevent normal core operation. An enabled feature may require its own dependencies and must fail safely.
- Evaluate complexity over the full lifecycle: configuration, code comprehension, resource use, security, testing, upgrades and ongoing maintenance. Document tradeoffs in the proposal or PR; remove redundant abstractions through behavior-preserving, reviewed changes rather than adding layers to satisfy metrics.
- Keep essential security, authorization, durable recovery, world integrity and exact-target destructive-action checks mandatory. Never make a safety invariant an optional power-user setting.

Do not make optional advanced capabilities prerequisites for personal
production readiness unless evidence establishes a real dependency. Preserve
the existing long-term reliability objectives as optional tiers or research,
not as promises or mandatory infrastructure.

**Future workload portability:** Preserve the existing separation of infrastructure and workload-specific behavior so that additional games and, if justified much later, non-game services can be evaluated without an unnecessary rewrite. This is design intent only; see [long-term workload portability](ARCHITECTURE.md#long-term-workload-portability-design-intent-only). The Minecraft reference lifecycle and second-game validation remain the priorities. Do not add speculative generic interfaces, dependencies, phases, milestones, release gates or implementation tasks on this basis. Any broader scope requires a concrete use case, evidence and separate approval under the existing scope discipline.

### Parallel delivery and evidence

Use the existing [coordination workflow](../GSC_COORDINATION.md) and [CLI](COORDINATION_CLI.md), active task claims, file reservations, isolated branches/worktrees and handoffs. Check current ownership before editing, coordinate shared interface changes and reuse work already underway. This prioritization applies to remediation work; it does not revoke other agents' authorization, block unrelated changes, or permit overwriting their work. Continue independent tasks when a dependency is occupied or blocked.

Record implementation status separately from verification: planned, partial, implemented but not runtime-connected, fake-tested, locally verified, live staging verified or production verified, as applicable. A completion claim needs source and reproducible evidence; green CI alone is not live verification. Keep unverified criteria visible. Respect independent review, required checks and my authorization for infrastructure spending, destructive actions and releases.

## Estimated timeline

These are deliberately conservative elapsed-calendar-time planning ranges measured from November 2026, not deadlines or estimates of continuous agent working hours. Plan for **24–36 months for the existing roadmap through Phase 7**, with a further **12 months of contingency** if necessary (up to 48 months as a planning allowance, not a completion promise). Milestones overlap and use the same starting point; do not add the ranges together. Progress may be faster, but no milestone is accepted before its evidence and safety gates are met.

| Milestone | Estimated calendar time from November 2026 | What needs to be proven |
| --- | --- | --- |
| Remediation foundation and supervised staging pilot | 3–6 months | Address critical runtime and maintainability defects; use a manually created isolated Proxmox VM and staging-only Wasabi storage to verify Paper readiness and backup and restore of a disposable world. Validate Vultr bootstrap separately before using the cloud path. |
| End-to-end reference lifecycle and alpha candidate | 6–12 months | Connect the real adapters and durable workflows; demonstrate routing, same-instance recovery, safe drain, verified backup, authorized staging-only destruction and successful redeployment with preserved world state; provide reproducible installation and independent review. |
| First approved production deployment | 12–18 months | Complete sustained staging and fault-injection verification, demonstrate safe recovery and rollback, and independently verify a fresh backup of the live world before an explicitly approved production cutover. Production destruction remains disabled unless separately authorized by me. |
| Operator usability and measured economic value | 18–24 months | Complete prioritized management and diagnostic functionality; validate operating costs, startup and recovery performance, backup efficiency and justified optional improvements. |
| Full existing roadmap through Phase 7 | 24–36 months | Complete production orchestration and scaling, release rollback, automated staging updates, and validation with another hosting provider and game, subject to their individual acceptance gates. |
| Additional contingency, if needed | 36–48 months | Allow for extended testing, provider changes, security remediation, integration rework, resource or budget constraints, and long interruptions in development. Replan beyond this window if evidence or resources require it. |

Reserve substantial calendar slack for independent reviews, repeated failure and recovery testing, provider outages and API changes, CI delays, development interruptions, competing workstreams, maintainer availability and authorization for isolated live tests. Parallel development is useful but does not eliminate dependencies or guarantee throughput. Do not accelerate a release by weakening safety checks, reducing meaningful verification or treating fake-tested functionality as live-tested. An incomplete or blocked milestone stays incomplete even if its planning window has passed.

Review these ranges after the first successful staging restore, after each major milestone, and whenever availability or scope changes materially. Keep the current-focus priorities above aligned with the existing coordination workflow; unrelated authorized feature work may continue in parallel. Candidate competitive features are not all committed deliverables and must earn their place through evidence of user value and maintenance cost.

The optional hosted subdomain service, other-language contributions, and advanced availability research beyond the existing Phase 7 scope are outside this schedule. Protocol 1.0.0 is published; this schedule concerns the remaining deployment and product milestones. Availability and durability objectives require separate measured evidence and must not be inferred from calendar progress.

## Phase 0: Project foundation

- [x] Set the license and project policies.
- [x] Document the architecture and safety boundaries.
- [x] Publish contribution guidance and security reporting.
- [x] Disclose AI use and state that AI is never required for development, builds, runtime, or operations.
- [x] Document the reference deployment and production/staging boundaries.
- [x] Draft core design, adapter contracts, configuration, and security model.

## Phase 1: Language-neutral protocol

**Status: [Protocol 1.0.0 published](https://github.com/amibamae/gameserver-controller/releases/tag/protocol-v1.0.0).** The immutable release is the interoperability baseline. The reference controller's scripted evidence is not live deployment qualification.

- [x] Set protocol-first, language-neutral, transport-independent principles.
- [x] Separate adapter calls from the management API.
- [x] Require the controller to work without a web panel; clients may be independent.
- [x] Draft common identifiers, resources, timestamps, versions, capabilities, errors, request context, and secret references.
- [x] Draft durable operation acceptance, status transitions, idempotency, deadlines, retries, cancellation, reconciliation, recovery, progress, and partial outcomes.
- [x] Publish the operation catalog and parameter schemas for server definition, provision, start, stop, backup, restore, and destroy.
- [x] Review common types and close their open decisions.
- [x] Review operation semantics, transitions, cancellation, and recovery.
- [x] Draft lifecycle states, transitions, preconditions, postconditions, and failure behavior.
- [x] Review lifecycle semantics and recovery edge cases.
- [x] Draft hosting, storage, execution, game, and integration contracts.
- [x] Review adapter contracts and capability behavior.
- [x] Draft adapter descriptors, capabilities, and protocol negotiation.
- [x] Finalize compatibility negotiation, constraints, and permissions.
- [x] Publish the draft management API and OpenAPI description; a hosted panel is not required.
- [x] Review API resources, authentication, pagination, events, and compatibility.
- [x] Draft security, authorization, audit, privacy, consent, and environment-isolation rules.
- [x] Review threat model, permission scopes, approvals, and audit integrity/retention.
- [x] Select draft standards: JSON, JSON Schema 2020-12, JSON-RPC 2.0, OpenAPI 3.2.1, RFC 3339, and RFC 8785 where required.
- [x] Validate schemas, references, examples, OpenAPI structure, and conformance fixtures in Go CI; document optional stdio transport. Runtime controller and transport implementation remain in Phase 2; other-language implementations are welcome.
- [x] Publish schemas, examples, test vectors, and conformance requirements.
- [x] Publish operation results for provision, backup, restore, and destroy, plus Velocity transfer request/result schemas.
- [x] Add CI validation and an executable conformance-fixture runner.
- [x] Register hosting instance-creation input and output schemas.
- [x] Extend schemas across storage, execution, game, and integration operations; finish hosting coverage and typed results.
- [x] Draft compatibility rules for negotiation, schema identity, evolution, and in-flight operations.
- [x] Review the protocol and freeze compatibility rules.

Other-language implementations are welcome, but they are not Phase 1 exit criteria or a release gate.

- [x] Release stable protocol 1.0.0 with implementation evidence from the normally started Go reference controller.

**Exit criteria:** Reviewed protocol semantics and compatibility rules; remaining choices resolved or explicitly out of scope; schemas, examples, OpenAPI, and behavioral conformance validation pass in Go. Phase 1 does not require a controller engine or other-language implementations. The published release and its evidence are described in the reference scope below.

## Phase 2: Go controller and fake-adapter harness

- Use Go for the initial controller and validation tooling.
- [x] Choose the first operation store: bbolt.
- [x] Implement durable operation acceptance with JCS request fingerprints, actor-scoped idempotency, and per-server locks.
- [x] Persist initial logical-server records atomically with accepted `server.define` operations.
- [x] Bundle protocol schemas and add a closed local schema registry.
- [x] Add the in-process adapter registry and scripted fakes for all five categories.
- [x] Validate the initial local v1 configuration without side effects; the normal controller now loads profiles and resolves configured credentials.
- [x] Add a bounded accessor for systemd credentials; the runtime uses it for configured integrations.
- [x] Persist immutable adapter-step inputs and schema-validated completed outputs with the exact capability identities.
- [x] Implement generic durable adapter dispatch, outcome persistence, reconciliation hooks, bounded safe retry, and restart recovery.
- [ ] Expand language-neutral behavior tests as contracts mature. In progress: the independent Rust consumer [`conformance-rs`](../conformance-rs/README.md) passes the full initial interoperability profile (17 fixtures, including RFC 8785 configure digests) plus the network-profile requirements, recomputes the package digests, and validates every schema and example. More fixtures follow as contracts mature.
- [x] Implement the metadata-only `server.define` and fake-adapter `server.start` and graceful `server.stop` workflows over the durable engine. The normal controller also admits provision, graceful stop, and start for servers with an opted-in reference profile.
- [x] Implement the generic durable `server.destroy` workflow with fake-adapter tests.
- [x] Implement the Go `server.backup` workflow with bounded capture/storage streams, readback verification, game validation, and lifecycle recovery.
- [x] Implement fake-adapter-tested Go workflow definitions for `server.provision` and `server.restore`; the opted-in reference profile composes both through normal startup; live provider integration remains Phase 3 work.
- [x] Add fake-adapter cases for workflow preconditions, definitive and ambiguous failures, timeout, bounded retry, accepted outcomes, and restart recovery.
- [x] Test compatibility, errors, idempotency, timeouts, and recovery without production services.
- [x] Establish build, test, dependency, and release practices that do not require AI.

**Exit criteria:** A minimal controller passes the agreed suite with fake adapters, no production credentials, and no live infrastructure.

### Protocol 1.0.0 reference scope

The published reference profile is one normally started controller that exercises
all seven standard operations (`server.define`, `server.provision`,
`server.start`, `server.stop`, `server.backup`, `server.restore`, and
`server.destroy`) with scripted adapters and durable state. Keep the
[stabilization gates](PROTOCOL_STABILIZATION.md) intact: prove interruption
recovery and reconciliation, verified backup and restore, and safe destruction.
Live deployment readiness is separate from protocol release evidence.

The 1.0.0 reference profile does not require operation cancellation (L74),
operation event streaming (L59), or the `execution.unit.restart` capability
(L64). Keep these limits visible in the profile statement. Retain the tested HTTP 501 `core.api.not_implemented`
responses for cancellation and events; use operation-status polling for
progress. Do not advertise standalone restart in this profile. This does not
defer controller crash recovery, remove same-VM recovery work, or turn missing
mandatory behavior into a conformance pass. Document which conditional
requirements do not apply; keep required rejection behavior tested.

Track the three features as post-1.0 follow-ups. Cancellation needs explicit
per-operation boundaries and durable reconciliation rules before runtime work.
For L93, if the first reference deployment needs per-server game configuration,
prefer a reusable controller YAML game profile over a new public API field.
Keep it separate from execution configuration, validate it before creating
resources, and pin the resolved non-secret settings or immutable revision for
recovery. Keep secret material out of the operation record. Do not make profile
generalization a release prerequisite.

## Phase 3: Local controller and safe manual lifecycle

- [x] Add a read-only Go setup planner for an existing Debian/systemd machine; it validates configuration and prints a redacted JSON plan without host changes or provider access.
- [x] Add local-only entry for configured provider credentials, encrypted as named systemd credentials with explicit replacement confirmation.
- [x] Add a local root-only API-key issuance and revocation CLI backed by a reusable authorized application service; the command requires an existing private store, exact scopes, explicit expiry, one-time token output, and exact revocation confirmation.
- [x] Add tested Go client operations to create, read, and update Vultr startup scripts without retrying ambiguous mutations.
- [x] Add a scrubbed Debian bootstrap template and an explicitly confirmed Go upload command; boot execution, readiness, and end-to-end validation remain open.
- [x] Bind capacity-backed VM creation to an exact Vultr startup-script ID and SHA-256 digest; verify the provider script before create and pass its ID in `script_id`. A provider-side content change between verification and processing remains possible and is documented.
- [x] Add an authenticated Go HTTP handler for operation inspection with exact server/environment scope checks and indistinguishable missing/inaccessible responses.
- [x] Add a disabled-by-default HTTPS runtime for operation inspection with fixed-audience bearer authentication, TLS 1.2+, private-key permission checks, and bounded HTTP timeouts.
- [ ] Complete [controller setup on an existing machine](CONTROLLER_SETUP.md) in Go. The CLI now installs a validated config, controller binary checked for Go build metadata and a runtime build identifier, hardened systemd unit, service account, and private state directories without changing service enablement or state; it checks stored provider credentials before any host change, records each mutating setup command in a local audit log, and rolls back every host change of a failed apply. End-to-end validation on a live host remains open.
- [x] Implement scoped, expiring, revocable controller API keys and enforce authentication and exact authorization for the implemented management routes before enabling remote access.
- Preserve password-backed sessions and delegated controller access as the future panel's integration contract; panel implementation remains out of scope.
- Implement the core and application services against the protocol.
- Build a local CLI for inspection, config validation, plan/preview, and operation monitoring.
- Implement Vultr hosting and standard OS selection.
- [x] Add explicitly confirmed Vultr VM creation through an atomic, source-controlled two-slot capacity policy: one production VM and one shared staging/testing VM. Unmanaged live production stays outside managed capacity.
- Add production adoption through the same policy; the live production server may remain unmanaged.
- Validate bootstrap execution and game readiness on fresh, isolated instances; include startup-script ID and digest in instance records.
- [ ] Complete Wasabi's S3-compatible storage adapter integration. The Go `internal/wasabistorage` package implements bounded put/get/head, prefix-fenced list with bound continuation tokens, readback-verified copy, exact-version delete, and versioning and retention inspection, with profile and environment checks, systemd credential references, SHA-256 verification, and optional exact-version enforcement. Configured reference backup and restore now use the storage adapter boundary; completing the live Wasabi lifecycle and demonstrating isolated restore remain open. See [the adapter status](WASABI_STORAGE_ADAPTER.md).
- [x] Keep each adapter implementation in its own file (`internal/controllerruntime/adapter_<name>.go`, registered from `init()`), and allow one adapter profile per file in `adapters.d/`, so adapters are added or removed by adding or removing files.
- Implement the Minecraft Paper adapter.
- Add dry runs, exact-target confirmation, approvals, durable operation tracking, and audit.
- Validate provision, readiness, backup, restore, and destroy on isolated resources.
- Keep the management API documented and implementable by independent clients. A hosted panel remains out of scope.

## Phase 4: Production lifecycle orchestration

- Provision a disposable instance and restore its selected world.
- Add Velocity readiness and routing.
- Route lobby players only after the backend passes readiness checks.
- For games without a proxy, add the optional lobby wake and managed DNS handoff described in [the design](NO_PROXY_DNS_HANDOFF.md); players reconnect after readiness.
- [x] Register the Velocity and [Cloudflare DNS](CLOUDFLARE_DNS_ADAPTER.md) adapters in the controller runtime from configuration (`implementation: velocity` / `cloudflare`), with a startup bridge identity check and DNS records derived from network profiles.
- [x] Resolve each server's network profile and refuse planning when a required integration capability is not advertised by an adapter in its environment (`internal/controllerruntime`, protocol schema `integrations:network-profile`, conformance vector `network-profile-requirements.json`). The management API submit route runs this check before accepting an operation.
- [x] Verify new pilot VMs by a single-use SSH host key before sending them secrets (protocol hosting section 6.1): the controller generates SSH keys or imports them, checks that the Vultr firewall group admits SSH only from the controller, and `gsc-pilot handoff` swaps and pins the host key, then sends the VM's Wasabi credentials and starts the restore. Live validation on a Vultr VM remains.
- [x] Watch each proxy bridge and notify operators when it goes down and when it comes back (integrations section 7). The monitor uses a failure threshold and backoff, re-checks proxy identity after any failure, and notifies by Discord/Slack/JSON webhook, SMTP email, ntfy push, and the controller log. Events carry no player data; see [notifications](NOTIFICATIONS.md).
- [x] The Velocity plugin moves waiting players to their server by itself once the controller has registered it and it passes the health check: 5 every 5 seconds by default, skipping players who chose the lobby (integrations section 3.3, vector `proxy-cohort-automatic-move.json`).
- Use them in workflows: register backends after readiness, move the waiting cohort, drain before stop, and update direct-join and backend DNS records.
- Record provision-to-Paper-ready duration locally for estimates and an advisory progress bar; offer separate owner-enabled sharing of boot-time averages to the hosted lobby/DNS service, with extra rejoin buffer and no provider credentials exposed.
- Detect when the backend is idle. Treat `idle_shutdown` as the minimum idle duration. Billing-aware timing, when enabled, only decides when an authorized action may run; disabling it does not skip the idle minimum or grant permission to shut down or destroy a VM. The decision logic is in `internal/scalingpolicy`; `internal/idlescheduler` requests lifecycle work through an injected interface. Runtime wiring is still gated by [#555](https://github.com/amibamae/gameserver-controller/pull/555).
- **Planned VM action policy:** Keep idle-shutdown enablement, billing-aware timing, and the VM action independent and per server. With idle shutdown disabled, neither VM action runs automatically.
  - **Stop and retain is an explicit opt-in instead of destroy.** Gracefully stop the VM and keep its disk and instance identity. On Proxmox, wake starts that same VM. The provider alone does not select retention. A failed stop never falls back to destroy; reconcile an unknown stop outcome before taking further action.
  - **Proxmox defaults to destroy only for an authorized disposable VM.** With per-server idle shutdown enabled and explicit authorization to destroy that controller-owned disposable VM, destroy is the default idle action unless the operator selects stop and retain. Before destroying, verify the exact backup and pass the existing idle, ownership, approval and timing checks. Neither the provider nor an omitted retain setting grants deletion permission. Leave unmanaged VMs and VMs with no authorized action alone. A stopped Vultr VM remains billable.
  - Before enabling automation, verify that an authorized disposable Proxmox VM defaults to destroy after backup verification; explicit retain stops and wakes the same VM; missing authority or failed backup verification prevents deletion; disabled idle shutdown prevents both automatic actions; and failed or ambiguous stop never falls back to destroy. This policy does not add a configuration key or enable any runtime behavior.
- [ ] After the base idle-retirement workflow is proven, implement [adaptive billing-aware timing and cutoff incident reporting](CORE_DESIGN.md#adaptive-idle-retirement-timing-future): measure end-to-end retirement duration locally, schedule against a conservative recent estimate with a one-minute completion buffer, increase reserved time promptly after clean misses and recover gradually after successful retirements within bounded timing. Preserve first/ongoing/resolution alerts, safe later-window retries, the exclusive cutoff and actual upstream-failure holds. This is a separate enhancement, not runtime activation or a waiver of #555.
- Add vertical auto-scaling: move a server along an operator-defined plan ladder through a `server.migrate` operation to a migration target server, sized for forecast traffic. A scale-up may skip rungs when many players keep joining, a scale-down moves one rung at a time, and a hold time and margin keep the server from switching back and forth. During the migration handover, players move to the migration target, and the old live server is destroyed only after its final backup is verified. A migration target server is the only case allowed to exceed two managed servers, controlled by `migration_targets.enabled` (default true) and `migration_targets.max_servers` (default 1, 0 for no limit), controller-wide with a per-server override. Vertical scaling itself has a separate per-server switch, `scaling.vertical.enabled`. See [the design](CORE_DESIGN.md#vertical-auto-scaling-planned).
- Add manual scaling: an operator schedules a move to any plan with the timing `immediate`, `end_of_billing_period` or `next_start` (the next boot after everyone has left). A manual move pauses auto-scaling for that server until it completes, and the operator is told and can turn auto-scaling off or on per server. See [the design](CORE_DESIGN.md#manual-scaling-planned).
- Fail closed if save, upload, verification, authorization, or cleanup checks fail.
- Reconcile unclear provider results and recover interrupted work safely.

## Phase 5: Releases and rollback

- Define immutable software release manifests.
- Store Paper, plugin, and configuration artifacts separately from world backups.
- Add compatibility metadata and checksums.
- Implement release listing, status, rollback preview, and rollback.
- Record the bootstrap revision and configuration used for each instance; support a previously approved revision.
- Retain the active release and the five previous known-good release bundles by default. Pin Paper and plugin versions and verify their artifact digests before loading them; preserve any additional bundle still needed by an active deployment or rollback. Store world backups separately. Bootstrap must not select executable JARs or plugins from a mutable world backup.
- Test rollback with copied worlds and isolated instances.

## Phase 6: Staging and automated updates

- Discover updates and build candidate releases.
- Test bootstrap candidates on fresh, isolated instances from standard provider OS images.
- Create staging deployments from timestamped copies of production backups.
- Keep staging read-only against production backups.
- For compatible routine updates, automatically test the pinned candidate in isolated staging using a copied world. Require Paper readiness, expected plugin loading, a join through Velocity, and backup/restore verification. Promote only on a pass and only if the operator opted in; otherwise keep the active release.
- For major Minecraft releases, world migrations, or uncertain downgrade compatibility, prepare the candidate and keep staging available for operator play-testing. Automated checks can mark it ready for review, but promotion requires an operator action approving the exact candidate.
- Before promotion, verify a pre-update world backup. Roll back the matching Paper and plugin bundle together. If the world format changed, restore that verified pre-update world rather than starting the old release against upgraded data.

### Security follow-ups before unattended Minecraft operation

- Use verified release artifacts for executables, and versioned, verified restore data for worlds. Replace in-place backup mirroring with upload, verification and promotion steps that preserve the prior known-good backup. Prove an independent restore before enabling automatic VM deletion.
- Require current provider identity and stopped-runtime evidence immediately before each new destructive dispatch, including after a pause or controller restart. Retain exact-plan approval and exact-backup checks. If evidence is stale or unclear, stop; reconcile any already-dispatched action rather than repeating it.
- Bind Velocity transfers to the exact live connection and current destination intent. Reject stale transfers after reconnect and remove player identity on disconnect; use only identity-free status if a short-lived disconnect record is needed.
- Isolate recovery from the disposable backend. Its credentials may write only to a per-instance ingest location, never delete or replace the last known-good backup or alter retention. A separately authorized controller verifies the exact uploaded version and promotes it, while independent, read-only recovery credentials can restore an exact protected copy without the source VM. Verify restore in isolation; keep destructive automation off if proof is missing.
- Verify the deployed ingress boundary on IPv4 and IPv6 before unattended use. Players can reach the intended public Velocity listeners but not Paper, the bridge API, or the controller management API directly. Keep management private. For off-host bridge access require mutual TLS and restrict the firewall to the authorized controller.
- Treat adapter executables as trusted until explicitly isolated; scope filesystem, network and credentials by adapter. Review dependency advisories for Go, Java, Python, and CI actions, and scan Git history for exposed secrets before claiming broader deployment readiness. Keep results private and redacted; rotate or revoke exposed credentials rather than only removing them from source.

## Phase 7: Other providers, games, and contributors

- Add a second hosting provider, with OVH as a candidate, to test provider independence.
- Add another storage provider if useful.
- Publish adapter guidance and conformance tooling.
- Add another game after the game contract stabilizes.
- Welcome adapter and tooling contributions in other languages; do not require them for release.
- Review trust boundaries and compatibility for plugins and extensions.

### Controller portability (implemented CI, service qualification ongoing)

Linux AMD64 and ARM64 remain the primary release targets, with Debian as the deployment reference. [#671](https://github.com/amibamae/gameserver-controller/pull/671) adds full native Windows AMD64 and ARM64 Go suites and scripted recovery checks. [#675](https://github.com/amibamae/gameserver-controller/pull/675) adds full native macOS AMD64/ARM64 suites and runtime tests in FreeBSD AMD64/ARM64 guests on scheduled, workflow-change and manual runs; FreeBSD ARM64 is cross-built and executes inside its guest. [#676](https://github.com/amibamae/gameserver-controller/pull/676) proves Debian 13 systemd startup after a real disposable-guest reboot, synthetic durable-state preservation and clean shutdown on both architectures. Keep OS/architecture evidence distinct, and report platform-specific skips explicitly. Windows and macOS service installation and reboot qualification, and Windows-hosted game execution, remain open. These checks do not establish production provider compatibility, availability or a new Protocol 1.0.0 requirement.

## Controller resilience and self-maintenance (future)

**Status:** Planned, not required now. These items are for future implementation, after the single-controller lifecycle is complete and stable. None of them are release gates today; see the [architecture notes](ARCHITECTURE.md#controller-resilience-future).

- Run two or three controllers for peer failover: the controllers elect who takes over, and exactly one is active at a time. Shared durable store, per-server locks, idempotency, and audit must stay authoritative across replicas so a takeover never double-dispatches an operation. Optional for operators who want the highest uptime.
- Self-healing controller: detect an unsafe state and spin up a replacement controller on the same machine to take over its duties, reducing the need for multiple replicas. Must be an audited lifecycle operation that verifies the exact target and environment, never bypasses lifecycle policy or authorization, and starts the replacement from the same durable state.
### Backup and replacement-controller recovery

- [ ] When the reference backup/restore runtime is ready, claim a bounded integration task in the existing coordination registry. Implement or verify the [world backup safeguards](CORE_DESIGN.md#world-backup-safeguards-planned) in the running controller. Exercise capture failure, partial upload, lost upload acknowledgement, checksum mismatch, out-of-order completion, restart before publication and pruning, and a restore racing cleanup. Reopen the durable store and assert the latest verified backup survives, protected backups are not deleted, and no destroy is dispatched after failed or uncertain verification. Reuse the scripted adapter harness and existing evidence map; do not start a second backup implementation.
- [ ] Add the [controller snapshot and operator recovery procedure](CORE_DESIGN.md#controller-disk-or-host-recovery-planned) to the existing operator docs as the capability is implemented. Rehearse on fresh disposable Proxmox with isolated Wasabi storage: restore a consistent controller snapshot, include a deliberately stale snapshot with an unresolved provider outcome, and confirm reconciliation adopts the existing healthy VM or holds for operator review with no duplicate create or unsafe delete. Separately restore a retained world into isolated Paper and verify the expected world and progress. Record scripted and live staging results separately.

### Compatible controller upgrades and optional automatic updates

- [ ] Implement graceful request draining and durable workflow handover on a single Go+bbolt host. Evaluate systemd socket activation (see [systemd.socket](https://www.freedesktop.org/software/systemd/man/latest/systemd.socket.html)) so new connections can queue within bounded limits while the old controller releases its exclusive bbolt lock and the replacement opens the store. Preserve accepted operations, immutable plans, idempotency, resource locks and uncertain outcomes; stop new mutating dispatch before handover, drain or durably record outstanding effects, and reconcile before resuming. Never allow simultaneous writers or dispatch from both versions. Preserve running game/proxy processes.
- [ ] Support an operator-invoked manual update first, then an explicitly enabled automatic update policy. Use the upstream GitHub repository's published, immutable controller releases and platform-specific artifacts, not an unattended `git pull` of mutable main followed by a privileged build or execution. Follow [release discipline](RELEASING.md): exact reviewed commit, immutable tag, CI evidence, release manifest and checksums. Establish authenticated artifact provenance (such as verified signatures or attestations with pinned trusted identity), verify integrity and compatibility before installation, and reject unexpected repository, version, platform, digest or signer. If source-based installation is supported, fetch only an explicitly selected verified release revision and build in an isolated unprivileged environment. Do not execute arbitrary repository scripts as the update mechanism.
- [ ] Make release discovery periodic, bounded and configurable; stable releases only by default when enabled, with explicit channel/version policy, version pinning, maintenance windows, manual pause and audit/status reporting. Default to manual updates; opt-in unattended promotion only for approved compatible controller releases. Require separate approval for major/incompatible changes, migrations without a proven safe rollback, or updates affecting running game servers, world formats or provider resources. Do not let repository unavailability, failed verification or rate limits interrupt the installed controller.
- [ ] Stage artifacts and validate configuration, store format, recorded workflow contract compatibility, permissions and available disk space before handover. Use immutable versioned installation paths and atomic activation, bounded readiness checks and durable update progress independent of the replaced process. Serialize update attempts. Retain a verified previous executable and configuration, and test safe rollback. Never restore an older database over acknowledged operations or authoritative world state to make an older binary start. If rollback compatibility cannot be established, fail closed with an explicit recovery procedure and maintenance window.
- [ ] Verify planned upgrade continuity under representative concurrent requests and active workflows on an isolated Debian/systemd host. Measure successful authorized requests within defined latency and freshness limits, not merely a listening socket. Include connection backlog saturation, in-flight requests, client disconnects/retries, interrupted provider calls, incompatible recorded contracts, invalid/tampered artifacts, failed startup, migration refusal, disk exhaustion, process loss during activation/rollback and repeated updates. Require no lost accepted operations, unsafe duplicate effects, unauthorized mutations or controller-induced game disconnects. Existing connections may need safe client retries; disclose any remaining request failures or latency violations. A compatible planned update should aim for zero user-visible request failures within the stated SLI; no claim of universal uninterrupted mutation processing, OS reboot continuity or zero downtime for incompatible migrations.
- [ ] Reuse the same update compatibility and recovery contracts for future optional HA rolling upgrades; do not require HA, PostgreSQL, Cloudflare, a custom distributed upgrade coordinator or a second host for the standalone path. Keep automatic game/plugin/world updates separate from controller self-updates and subject to existing staging and approval rules.

### Optional activity-aware maintenance scheduling

- [ ] Start with operator-defined maintenance windows and fresh, authenticated idle checks. Then evaluate opt-in local aggregate activity history to recommend or automatically select low-activity windows for compatible updates. Keep manual scheduling, updates and fully non-disruptive handovers available without historical monitoring; enabling monitoring does not authorize unattended updates, admissions changes or host maintenance.
- [ ] Use existing game/proxy session and readiness contracts where sufficient. Observe all affected game servers, proxies, lobbies and direct-join paths, including active matches, reservations, pending wake requests and players in transit. Store only the minimum aggregate counts and timestamps needed for scheduling; do not persist player identities, IPs, individual histories or credentials. Activity collection is disabled by default and separately configurable from update authorization. Keep records local, scope access, bound sampling/storage/retention, support stopping collection and purging history, and apply existing privacy/consent rules. External sharing is a separate opt-in, never a prerequisite. See [SECURITY.md](../SECURITY.md).
- [ ] Use simple time-of-day/day-of-week statistics with configurable timezone, sampling, history retention, minimum idle duration, required freshness, minimum sample coverage, window length, maximum deferral and operator blackout periods. Illustrative initial settings: sample every 60 seconds, retain 30 days, require at least 15 minutes of verified continuous inactivity before disruptive work. These are tunable design candidates, not fixed protocol requirements. Missing, inconsistent or stale observations are unknown, not zero; insufficient history falls back to approved fixed windows and fresh checks. Handle timezone/DST changes and interruptions without inventing idle evidence. No external analytics platform or machine learning required.
- [ ] Predictions only choose when to attempt maintenance. Before disruptive work, acquire the applicable durable maintenance/resource exclusion, establish a fresh authoritative empty-session view across all affected admission paths, fence or drain new admissions, recheck pending demand and in-flight operations, and verify storage protection, compatibility and rollback requirements. Preserve unrelated workloads. If inactivity, ownership, admission fencing or backup safety cannot be proved, defer; if players arrive before disruption begins, cancel/defer or safely redirect them. Once work begins, complete or recover safely, bound the interruption and restore admission only after fresh readiness. Reconcile failed updates or controller restarts without leaving an indefinite maintenance lock or reopening an unsafe endpoint. Never treat a prediction or historical count as permission to interrupt players.
- [ ] Prefer compatible controller handovers without disruption and, where configured, rolling proxy/lobby maintenance with verified remaining capacity. Schedule disruptive Paper/plugin, storage or host updates only when their full affected scope is safe, including non-game workloads on a shared host; use existing staging, final-save/backup, explicit approval and exact-target rules. Security deadlines may alert or request an approved maintenance window, but must not silently override safety, force disconnects, bypass update verification or authorize major/world-format migrations.
- [ ] Test synthetic activity patterns, sparse history, missed samples, stale/unreachable proxies and direct endpoints, new joins racing maintenance, outstanding reservations, overlapping updates, clock/DST changes, interrupted handover, storage outage, restart and rollback. Verify default-disabled collection, bounded retention and opt-out, no personal-data leakage, and uninterrupted baseline operation when monitoring is disabled. Measure actual player disruption, update success and deferral rather than claiming availability based on predictions.

These are future implementation and evidence requirements, not features already available, new Protocol 1.0.0 release gates or authorization to enable automatic production updates. Start with the simplest safe manual handover, then add unattended release promotion only after the manual path and failure recovery have been independently verified.

## Future management clients

Web, desktop, and mobile clients may develop in parallel; the controller does not depend on them.

- Maintain a documented, versioned management API.
- Let third parties build clients without changing the core.
- Keep authentication, authorization, approvals, audit, and safety rules in the controller.
- Do not require maintainers to host a web panel.
- Do not expose provider credentials or let clients bypass lifecycle policy.

An optional hosted offering could expose the same API to customer applications
and assign join subdomains under a service-owned domain. This is a future
deployment option, not part of the local pilot or a commitment to run a web
panel. The current single-controller state store must not be exposed as a
shared customer service. Tenant-scoped API authorization, persisted state and
idempotency, locks, credentials, DNS record ownership, quotas, rate limits,
audit, and operational isolation are prerequisites; see the [architecture
notes](ARCHITECTURE.md#optional-hosted-control-plane). Treat this as a separate
multi-tenant security and operations milestone after the single-tenant
lifecycle works.

## What counts as complete

A phase needs more than code. Include documentation, configuration examples, automated and failure-path tests, security and permission review, and isolated validation. Keep secrets and production data out of the repository. Require operator approval for production-impacting changes.

Protocol completion also requires language-neutral schemas and examples, compatibility rules, and a passing suite for the initial Go implementation. Other implementations may run that suite as optional contributions.

## Reference deployment

The first end-to-end target is Vultr, Wasabi, Paper, and Velocity on Debian. Keep existing infrastructure running while developing and testing the controller separately. Do not replace production scripts until equivalent behavior is implemented, tested, and deliberately migrated.

## Current state and next work

- **Released:** [Protocol 1.0.0](https://github.com/amibamae/gameserver-controller/releases/tag/protocol-v1.0.0) defines all seven standard operations. The normal Go reference controller exercises them with scripted adapters, durable bbolt state, restart recovery and exact-plan approvals for restore and destroy. The pilot CLI separately supports supervised backup, explicitly confirmed capacity-backed Vultr creation and scoped capacity adoption. None of these proves the production player journey.
- **Merged, not live-verified:** [#660](https://github.com/amibamae/gameserver-controller/pull/660) adds supervised attachment of an existing Proxmox staging VM; [#661](https://github.com/amibamae/gameserver-controller/pull/661) reads its saved attachment evidence offline; [#662](https://github.com/amibamae/gameserver-controller/pull/662) adds read-only Paper and systemd observations. These do not power on a guest or demonstrate a completed [staging rehearsal](MINECRAFT_STAGING.md).
- **Next implementation:** Prove the P0 lobby-to-restored-backend path with scripted adapters first. Standalone restore exists, but the shipped reference profile refuses provision-time restore and treats destroy as final; see [reference lifecycle configuration](CONFIGURATION.md). Add an opt-in staging path that resolves a trusted, same-world, exact-version backup before first start, without weakening the shipped profile or adding a public operation just for the prototype. Treat safe retirement and a second cold wake as separate acceptance evidence.
- **Still gated:** Verify bootstrap and backup isolation, exact-instance destruction freshness, and connection-bound Velocity transfers. Run the isolated Proxmox and capped Vultr/Wasabi rehearsals before production automation. [Idle-shutdown PR #555](https://github.com/amibamae/gameserver-controller/pull/555) remains on hold; automatic production deletion stays off. Keep the existing scope discipline and planning ranges; don't count local commits, prototypes or scripted tests as deployed features.
