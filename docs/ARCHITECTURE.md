# Architecture

**Status:** Proposed. Some protocol tooling and local controller components now exist; the full lifecycle controller and production adapters remain design targets.

## Goal

I want the Go controller to coordinate game-server infrastructure without tying its core to one cloud provider, storage vendor, or game. The first reference stack is Vultr, Wasabi, Paper, and Velocity. A new provider or game should fit through an adapter, not a maze of provider-specific branches in lifecycle code. Contributors can build adapters and clients in other languages.

## Components

~~~text
Operator / CLI / API
        |
Core Controller
   | Lifecycle Orchestrator
   | Release Manager
   | Policy and Security
        |
Adapter Contracts
   | Hosting     | Storage      | Execution      | Game
   | Vultr       | Wasabi       | systemd        | Minecraft/Paper
        |
Integrations: Velocity, DNS (Cloudflare), monitoring, notifications
~~~

## What the core owns

The core owns workflow policy and state transitions. It does not call vendor APIs or issue game-specific commands directly.

- **Lifecycle:** desired state, operation coordination, locks, retries, deadlines, and safe shutdown.
- **Provisioning:** request instances through declared hosting capabilities, then apply a selected bootstrap revision and operator configuration.
- **Backup:** coordinate a consistent save, upload, verification, restore, and retention.
- **Release management:** track immutable software manifests, validation, approval, promotion, and retention.
- **Staging:** create isolated candidates from an explicitly selected production backup.
- **Rollback:** return to an earlier software or host baseline without violating world compatibility.
- **Security:** manage secret references, permissions, audit, and consent decisions.
- **Configuration:** validate settings and publish stable, versioned schemas.

## Adapter boundaries

The protocol works with ordinary VMs and service managers. Container and Kubernetes adapters are optional. See [ADR 0003](decisions/0003-execution-agnostic-runtime.md).

### Hosting

A hosting adapter handles instance creation, inspection, start, stop, reboot, and destroy calls. It may also report regions, plans, standard OS offerings, bootstrap delivery, SSH keys, network state, or firewall capabilities. Vultr is the first target; OVH may help test portability later.

Provider capabilities differ. The core must not assume the same OS catalog, bootstrap mechanism, private networking, or instance lifecycle everywhere.

### Storage

A storage adapter uploads and downloads objects, reports metadata and checksums, lists within an allowed scope, and deletes only when authorized. It declares features such as versioning or object lock. Wasabi's S3-compatible API is the first target.

### Game

A game adapter defines installation, configuration, runtime needs, startup and shutdown, readiness, health, data paths, backup consistency, compatibility, and migration. Minecraft Java with Paper is first.

### Execution

An execution adapter runs and inspects a unit on an already provisioned environment. The first reference is systemd on a Linux VM. Optional adapters may target containers or Kubernetes.

Keep game behavior separate from process management. The execution adapter starts a unit. The game adapter says what to install, how to save it safely, when it is ready, and which versions can open its data.

### Integrations

Integrations connect the core to proxies, DNS providers, monitoring, alerts, and notifications. They follow documented interfaces and cannot bypass lifecycle or privacy policy. Velocity is a proxy integration, not a hosting provider. DNS is an integration too: it points names at servers but does not create or own them. Whether a server needs a given integration is set by its network profile, not by the category; a game without a proxy requires DNS, while this Minecraft deployment uses it only optionally for backend hostnames.

## Deployment naming and optional infrastructure

I keep deployment-specific naming conventions outside the controller's core and public protocol. Operators can use their own hostnames, display names and non-secret labels wherever existing configuration and adapter capabilities permit them. For managed backend DNS, reuse the existing `backend_hostname_template` and its uniqueness and zone validation rules (see [configuration](CONFIGURATION.md)); do not add a second naming mechanism. Hosting names, provider labels and optional backup annotations remain subject to the provider's native constraints. Human-readable names never replace authoritative server, instance, environment, world, backup or ownership identities, and renaming must not retarget operations, change lineage or bypass authorization, reconciliation or destructive-action safeguards.

Additional local or cloud infrastructure can be integrated through the existing hosting, storage, execution, game and integration boundaries when a demonstrated need justifies it. Preserve the standalone deployment and existing protocol compatibility: no particular naming theme, reverse proxy, monitoring service, virtualization platform or HA component is a universal prerequisite. Reuse existing contracts and capability checks; unsupported operations must fail safely. This is design intent, not a claim of implemented naming fields or provider support, and not a new implementation milestone or release gate. Prioritize the reference lifecycle and the existing [roadmap](ROADMAP.md#current-focus-product-readiness-and-competitive-usefulness).

## Long-term workload portability (design intent only)

GSC is a game-server controller first. Minecraft/Paper is the reference workload, and additional games are the next practical test of portability. In the longer term, the existing infrastructure and lifecycle boundaries may also be useful for non-game server software (for example, web services, media servers or on-demand workers). This is an architectural option to preserve, not an implementation commitment, universal compatibility claim, new release gate or change to the current product scope.

- Keep hosting, storage, execution, integration and durable lifecycle policy independent of a particular game's implementation where the existing contracts already permit it. Keep workload-specific installation, configuration, readiness, health, activity, save/quiesce, data compatibility and migration behavior at the existing game adapter boundary. Do not make game-specific notions such as player count, proxy transfer or world format universal assumptions in infrastructure adapters.
- Preserve the current five adapter categories, wire contracts, operation semantics and standalone deployment. Do not rename the game adapter, add a generic workload interface, universal configuration schema, new scheduler, plugin framework or dependency merely to anticipate future use cases. Reuse existing contracts; refactor only when real implementations demonstrate a shared need and the change is simpler than the alternatives.
- Different workloads may have materially different persistence and availability requirements. Zero players is not proof of application inactivity; a file archive is not proof of database consistency. Any future workload must declare supported capabilities and demonstrate safe readiness, admission/drain, data consistency, recovery, compatibility and exact-target destructive-action behavior appropriate to its workload. Reject unsupported operations explicitly. Never weaken existing world-protection, authorization, isolation or fencing invariants to accommodate a new workload.
- After the reference lifecycle is proven, use a second real game to validate boundaries before considering non-game support. If an independently justified non-game use case later warrants development, review its requirements and alternatives, including existing orchestration tools; use an isolated proof of concept and independent review before evolving the protocol under its compatibility policy. Keep extensions optional and verify that the existing Minecraft and standalone paths remain unaffected.

No implementation work is required solely by this design intent. Follow [roadmap scope discipline](ROADMAP.md#competitive-review-and-scope-discipline) and the [engineering guardrails](../CLAUDE.md#engineering-quality-and-delivery-guardrails). Do not defer the current lifecycle or add generic abstractions in anticipation of hypothetical workloads.

## Optional hosted control plane

The documented management API could later be offered as a hosted service. The service could assign customers names under a service-owned domain for game joins and let customer applications call the same versioned API. A hosted API and a web panel are separate choices: the API can exist without a first-party panel.

The current controller is a local, single-controller design with a local bbolt state store. It is not safe to expose directly as a shared multi-customer service. Before hosting it, tenant identity and authorization must be enforced on every API request and persisted operation; operation idempotency, locks, state, audit events, credentials, DNS records, quotas, and rate limits must all be tenant-scoped. A tenant must only update the exact subdomain and records assigned to it. Provider secrets and spending limits need explicit ownership and isolation rules. The service also needs abuse handling, audit retention, incident response, and backup/recovery plans.

Customer applications should receive scoped API credentials, never Vultr, Wasabi, or DNS provider keys. The API should submit requests through the same controller authorization, capacity, readiness, and lifecycle checks used by first-party clients. Assigning a join subdomain does not itself provide a game proxy or transfer active connections; for direct-join games, use the optional [lobby and DNS wake flow](NO_PROXY_DNS_HANDOFF.md), including its reconnect and DNS-cache behavior.

This hosted deployment is a future product option, not a current commitment or implementation. Keep the API contract transport-independent so local and hosted deployments can share it, while treating multi-tenancy as a separate security milestone rather than assuming it follows automatically from hosting the existing binary.

## Controller resilience (future)

**Status:** Planned. The controller is currently a local single-controller design with a local bbolt state store and one process of ownership at a time. Multi-controller operation and automatic self-healing are future work and are not implemented.

### Multiple controllers with failover

An operator may run two or three controllers to reduce downtime when one fails. The extra replicas are optional: they are a resilience upgrade for operators who want the highest uptime, not a requirement. When more than one controller is present, the controllers must decide who takes over before any of them acts, and exactly one of them is the active controller at a time.

For this to be safe, the design must keep the existing invariants intact: the durable operation store, per-server locks, idempotency, and audit must remain authoritative and shared across the replicas, so a takeover never runs two controllers against the same state or double-dispatches an operation. Election must be explicit and auditable: a controller that takes over must record why the previous active controller was considered failed, and recovery must be a restart-recovery pass (no new adapter calls) rather than a speculative one.

### Self-healing controller

A controller should be able to recover itself. When it detects that it cannot safely continue, it can spin up a replacement controller on the machine it is already running on to take over its duties. Self-replace reduces the need for multiple replicas: a single controller that can replace itself covers the common failure modes. The optional extra controllers above remain useful for the highest-uptime operators, who combine self-healing with peer failover.

Self-replace must stay inside the same safety boundaries as any other lifecycle action: it is an audited operation, it must verify the exact target and environment before acting, and it must never bypass lifecycle policy, authorization, or the durable store. The replacement must start from the same durable state, not a fresh or partial one.

### Controller auto-update

The controller should be able to update itself automatically, but this is future work and is only in scope once the rest of the controller lifecycle is implemented. Auto-update must respect the same release discipline as every other artifact: immutable versioned releases, validation before promotion, compatibility and world-format checks, and an operator-approved path for anything that could affect a running server. It must never replace a running controller with an unvalidated build, and it must coordinate with self-healing and failover so an update never drops ownership of live state.

## Production and staging boundaries

- **Production** owns the live world and production backup write credentials. Staging cannot write there.
- **Staging** restores a timestamped copy of one selected production backup. It uses separate credentials with read-only access to production, writes only to staging storage, and cannot sync the test world back into production.
- **Bootstrap** prepares a new instance from a provider-supported OS image. Bootstrap code contains no credentials or live world. Grant storage credentials separately, only to the steps that restore data.

## Bootstrap and release lifecycles

Bootstrap scripts and game releases are separate, versioned artifacts. Validate and promote them independently.

### Bootstrap

Start from the provider's standard OS offering. Apply one selected, versioned bootstrap and operator configuration. Validate it on fresh, isolated instances. Record the source revision, checksum, inputs, and result for each provision operation.

### Game releases

A release may include Paper, plugin JARs, server and plugin configuration, a manifest, checksums, and compatibility metadata. Keep world/player data, OS media, Java installations, rclone binaries, logs, and temporary staging files out of the release.

Treat releases as immutable. The proposed archive keeps five approved software releases, the current release plus four previous ones. Keep candidates until accepted or rejected. Never delete an artifact that an active deployment or rollback still references.

## Compatibility and rollback

Software rollback and bootstrap rollback are different operations. To restore an earlier host baseline, create an instance from a provider-standard OS and apply a previously approved bootstrap revision.

Every production backup records its Minecraft version and world-format compatibility. Keep a verified pre-migration backup before a major-version change. Do not assume an older Paper release can open a world already migrated by a newer one.

Promoting software or bootstrap does not approve a world migration. Major Minecraft upgrades and migrations require explicit operator approval.

## Safety invariants

The lifecycle protocol defines public state transitions. These rules must hold across adapters:

1. Do not destroy an instance with unsaved data until its backup is uploaded and verified.
2. A failed or uncertain backup blocks destructive cleanup.
3. Staging cannot write to production backup storage.
4. Configuration stores secret references, not credential values.
5. Every operation is auditable and has explicit status, deadlines, and recovery behavior.
6. A failed candidate cannot silently replace an approved production release.
7. Before destructive work, verify the exact target and environment.
8. Adapters cannot bypass core authorization, consent, or environment isolation.

Optional telemetry starts disabled. Identifiable player telemetry requires informed opt-in from the server owner and each affected player. See [SECURITY.md](../SECURITY.md).

## Remaining implementation work

Go is selected for the initial implementation. The operation store, in-process adapter boundary, `jsonrpc-stdio-v1` process transport, generic durable workflow engine, fake-adapter-tested lifecycle workflows, and bounded systemd credential accessor now exist. `internal/controllerruntime` builds them into `controller serve` from the configuration: the schema registry, bbolt store, adapter registry with configured Wasabi and process adapters, credential resolver, and workflow engine, followed by startup recovery that makes no adapter calls. Only `server.define` is registered in that runtime so far. Still to build: the submit and resume routes with the acceptance service, registration of the other lifecycle workflows once their hosting, execution, and game adapters exist, proxy-drain and force-stop authorization, audit/event retention, per-game health checks, and approval rules for destructive actions. A shared hosted service also requires tenant isolation and operational controls; see the hosted control-plane section above.
