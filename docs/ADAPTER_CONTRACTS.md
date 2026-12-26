# Adapter Contracts

**Status:** The contracts remain language-neutral. The repository has an initial Go in-process adapter API and a generic durable workflow engine; standard lifecycle workflows, production adapters, and the optional process transport are not implemented.

The detailed drafts live under [protocol/adapters](../protocol/adapters/README.md): hosting, storage, execution, game, and integration.

## What exists in Go

### Adding or removing an adapter

Each built-in adapter implementation is one file, `internal/controllerruntime/adapter_<name>.go`:
- the settings type for its config block, and its validation;
- the code that builds (and, if needed, starts) the adapter;
- an `init()` that registers both with `registerAdapter`.

To add an implementation, add such a file next to the existing ones: [`adapter_wasabi.go`](../internal/controllerruntime/adapter_wasabi.go), `adapter_process.go`, `adapter_velocity.go`, and `adapter_cloudflare.go`. To remove one, delete its file. Configurations that select it then fail validation with a clear message. Nothing else lists the implementations: `config.RegisterImplementation` and the runtime builder registry are filled from these files. The adapter packages themselves (`internal/wasabistorage`, `internal/velocityproxy`, and so on) stay independent of configuration. An adapter that runs as its own executable needs no new Go file; configure it with `implementation: process`.

The Go registry validates adapter descriptors and capability inputs and outputs against the bundled protocol schemas. Scripted in-process fakes cover all five categories for local tests. The registry is a boundary and test harness; it does not implement lifecycle policy, authorization, or provider behavior. The separate [workflow engine](WORKFLOW_ENGINE.md) persists adapter calls and reconciles uncertain outcomes, but the standard lifecycle workflows are not wired yet.

`internal/adapterprocess` implements the optional [`jsonrpc-stdio-v1`](../protocol/rpc/transport.md) process transport. `adapterprocess.Start` runs an adapter executable directly (absolute path, explicit arguments, an explicit environment with nothing inherited, never a shell), negotiates the protocol version, and checks the descriptor; the resulting `Process` registers with the same registry as an in-process adapter. `adapterprocess.Serve` runs any Go adapter behind stdio. It refuses an `adapter.invoke` for a capability that its `adapter.describe` answer does not list, before it attaches streams or calls the adapter, with error code `adapterprocess.unsupported_capability` and category `unsupported_capability`. A stream capability counts only when local streams were negotiated. Calls are serialized. A crash, a missed deadline, a malformed frame, or any other output on stdout stops the process, and the registry reports an in-flight mutating call as possibly having side effects so the workflow reconciles it. That call is never resent; a later call starts the adapter again, with a bounded backoff, and requires the same descriptor (see `implementation: process` in [CONFIGURATION.md](CONFIGURATION.md#adapter-implementations)). Limits for now: the `local-unix-stream-v1` byte-stream profile is negotiated only on Linux and only when `stream_socket_root` is set, and without it a process adapter that advertises `storage.object.put` or `storage.object.get` is rejected at start; `adapter.reconcile` and concurrent calls are not supported.

Before an adapter step runs, the operation records its validated input and exact adapter/capability version. A confirmed result records the schema-validated output. Durable step snapshots may contain secret references, never resolved credentials.

## Rules shared by every adapter

- The core defines the contract; the adapter implements it.
- Each adapter declares its identity, version, configuration schema, capabilities, constraints, permissions, and compatibility.
- The controller checks optional capabilities before calling them.
- An unsupported capability must return a structured error. Do not silently imitate it.
- Keep provider identifiers opaque and scoped to the adapter and environment.
- Mutating calls carry operation and correlation IDs, plus an idempotency key when the capability supports one.
- Redact credentials and unnecessary player data from diagnostics.
- Adapters cannot bypass core authorization, environment isolation, safety policy, or consent rules.

A descriptor records a stable ID such as `hosting.vultr`, display name, adapter and contract versions, configuration schema version, capabilities, permission scopes, read-only diagnostics, and compatibility notes. It describes behavior; it does not grant permission. The core records which descriptor and capability snapshot an operation used.

## Hosting providers

The hosting adapter translates provider-neutral requests into provider API calls. Depending on its declared capabilities, it can list regions, plans, and OS offerings; inspect, create, start, stop, reboot, or destroy an instance; inspect network or firewall state; and deliver a bootstrap reference or report its status.

A create request may name an opaque OS offering ID, readable distribution and version, region, plan, hostname, labels, SSH-key and firewall-policy references, a protected bootstrap revision, environment, logical server ID, architecture, and minimum resources.

Never send passwords, private keys, API tokens, or storage credentials in the request. Providers do not share one OS catalog, bootstrap mechanism, network model, or lifecycle contract.

## Storage providers

The storage adapter uploads, downloads, lists, inspects, verifies, copies, and deletes objects when the action is explicitly authorized. It declares optional features such as versioning and server-side copy.

A backup record should identify the adapter and bucket, object key, length, checksum algorithm and digest, timestamps, artifact type, server and environment, source operation, and available encryption or version metadata.

An upload acknowledgment does not verify a backup. The core must confirm integrity before destroying compute. Staging may read selected production backups, but cannot write to or delete them. Keep release-artifact permissions separate from world-backup permissions.

## Execution environments

The execution adapter manages a process or workload on a provisioned host. The first reference is systemd on a Linux VM. Containers and Kubernetes remain optional.

The execution adapter reports service state. The game adapter defines installation, save behavior, readiness, data paths, and version compatibility. See the [execution contract](../protocol/adapters/execution.md).

Operators who need the everyday start/stop/save/drain flow and where each step is handled (execution vs. game adapter vs. proxy bridge) should use the [operator quick reference](OPERATOR_OPERATIONS.md).

## Game servers

The game adapter defines installation and configuration, runtime needs, health and readiness, persistent paths, backup consistency, compatibility, and migration.

An operation that starts a unit needs `execution.unit.inspect` and `game.readiness.check` at version 2, which report `runtime_id`. This covers `server.start`, `server.provision`, `server.recover`, a `server.backup` that resumes the server, and a `server.restore` with `start_after_restore`. The readiness result must name the started runtime and be observed no earlier than 30 seconds before the check was sent, so keep host clocks synchronized.

Its proposed operations include release description, install and validation, start and graceful stop, save or flush, health and readiness checks, data-path description, backup validation, compatibility checks, and supported migrations.

A running process may still be unready. Paper startup logs are one signal; the adapter also needs to check required health signals and plugins. It must distinguish starting, running but not ready, ready, degraded, stopped, and failed.

The game adapter explains how to save data consistently. The core coordinates transfer and verification. Copying files by itself does not prove a backup is valid.

## Integrations

Integrations connect the core to proxies such as Velocity, DNS providers such as Cloudflare, monitoring, alerts, and notifications. Each declares events and actions, permissions, side effects, retry and idempotency behavior, timeouts, transmitted fields, and privacy implications.

A proxy adapter may inspect, register, drain, and unregister a backend and report player counts. It routes players only after the core confirms readiness. It must not route to a backend that is provisioning, starting, validating, degraded, or failed. A broad transfer must identify and validate every affected player and destination. The proxy may send new joins to a backend on its own only while the core has it registered and routable, and may send players to an operator-configured fallback (such as a lobby) while they wait.

A DNS adapter inspects, sets, and deletes individual managed A/AAAA records. A record that players join through directly is changed only with a current readiness assertion for the exact instance.

### Per-server network profile requirements

"Integration" describes what an adapter is responsible for, not whether it is optional. Each server's network profile declares what that server needs:

| Join mode | Example | Requires |
|---|---|---|
| `proxy` | Minecraft behind Velocity | Proxy backend and transfer capabilities |
| `direct_dns` | A game without a proxy, such as FiveM: players join a lobby, are told the estimated boot time, and rejoin once DNS points at the ready server | DNS record capabilities for the join hostname |
| `none` | Operator hands out the address | Nothing |

A profile may also give each backend a managed backend hostname that points at its instance, so the proxy reaches it by name and an IP change only updates DNS. That also requires the DNS capabilities.

The controller refuses to plan operations for a server whose profile requires a capability no registered adapter provides. It never skips a required routing or DNS step. The normative rules are in [the integration contract](../protocol/adapters/integrations.md#6-network-profile-requirements). The local configuration validates a per-server [network profile](CONFIGURATION.md#network-profile); the runtime does not use it yet.

## Request and result shape

Requests carry an operation ID, correlation ID, logical server and environment where relevant, deadline, idempotency key when supported, authorization context supplied by the core, and secret references only.

Results report status, observed state, opaque resource or provider-operation references, a structured error category, safe diagnostics, retryability, and recovery guidance.

Normalize errors using the categories in [core design](CORE_DESIGN.md). Keep raw provider responses only after redaction and under an explicit diagnostic policy.

## Contract tests

Test every adapter for:

- A valid descriptor and declared capabilities.
- A clear error for unsupported capabilities.
- Side-effect-free read-only inspection.
- Operation IDs on mutating calls.
- Correct classification of timeouts and transient errors.
- Redaction of credentials and sensitive data.
- Environment and resource-reference isolation.
- Core-issued authorization for destructive calls.
- Safe idempotent retries where the provider supports them.
- Accurate reporting of partial provider failures.

Use fake adapters for core tests. Test production adapters only against isolated resources, never production.

## First adapter targets

| Contract | First target | Possible later target |
|---|---|---|
| Hosting | Vultr | OVH or another provider |
| Storage | Wasabi through its S3-compatible API | Other object stores |
| Execution | systemd on Debian VM | Containers, Kubernetes |
| Game | Minecraft Java with Paper | Terraria, Valheim, ARK |
| Integration | Velocity proxy; [Cloudflare DNS](CLOUDFLARE_DNS_ADAPTER.md) | Other proxies and DNS providers, monitoring, notifications |

These are the first design targets, not a promise that providers or games expose identical capabilities.
