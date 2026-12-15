# Rehearse Minecraft before production cutover

Use an isolated VM or a dedicated bare-metal machine that meets the
controller and game runtime requirements. No particular hypervisor or host
provider is required. Debian is the reference for the service installation.
Keep your existing public proxy and lobby serving players until a separate
production cutover is approved.

| Role | First rehearsal | Intended hosted deployment |
| --- | --- | --- |
| Controller | Dedicated staging service on a VM or bare-metal host, with its own state and credentials | Debian service on the always-on host, with a separate production database |
| Player entry point | Private staging Velocity and lobby, reachable only by testers | Existing public Velocity and Paper lobby; keep them outside the disposable backend lifecycle |
| Game backend | One isolated backend on a VM or dedicated host with a throwaway Paper world | For disposable hosting, one fresh VM on demand; no paid standby backend |
| World storage | Separate versioned Wasabi bucket or tightly scoped staging prefix | Production storage and credentials isolated from staging; the disposable guest cannot overwrite or delete protected backups |

### Rehearse before switching players

1. Start with a normally launched controller and scripted adapters. Prove that
   overlapping lobby requests and a lost create reply share one durable
   operation without a second create, including across controller restart.
2. Prepare an isolated backend with a throwaway Paper world. Configure the
   adapter for that host, and use only lifecycle actions the candidate
   actually supports. Restore a
   verified, pinned test backup, check for a known world marker, and require
   fresh Paper readiness and a successful Velocity backend ping before a
   test player moves. A disconnect or reconnect invalidates the old transfer.
   Record the candidate SHA and outcomes; keep player identities and secrets
   out of the report.
3. A rehearsal on one host does not prove provisioning or routing on a
   different provider. If production uses on-demand cloud VMs, separately
   approve a capped rehearsal on the intended provider: one disposable VM, a throwaway world, staging-only Wasabi
   credentials, and no automatic deletion. If the always-on host has enough
   capacity, use a separate private staging proxy there without changing its
   live routes. Verify the intended restore and routing path, inspect the VM
   state afterwards, and have the operator clean up the identified test VM
   and confirm billing has stopped.

### Prepare an isolated Vultr wake rehearsal

Use a separate Debian VM or bare-metal host for the staging controller,
Velocity, and Paper lobby. Give them their own service identities, config
directories, bbolt database, listener addresses, and credential references.
Leave the live InterServer proxy, lobby, world, and public DNS in service.
Keep the staging player listener private and use a tester-only hostname.

- In staging `velocity.toml`, register the staging Paper lobby as a
  static server and make it the default destination. In the GSC plugin
  config, point `routing.fallback` to that server. Map the rehearsal
  hostname in `routing.forced-hosts` to the managed Survival backend.
  Give the bridge a distinct staging proxy ID. Keep the bridge on
  loopback when the controller is on the same host. Use private ingress
  and [mutual TLS](CONFIGURATION.md#velocity-bridge-mutual-tls) if they are
  on separate hosts. See the [Velocity plugin setup](../plugins/velocity/README.md).
- Use a dedicated versioned Wasabi staging bucket or a separately scoped
  staging prefix. Set `wasabi.require_version_ids: true` and bind the
  adapter's environment, storage profile, container, and prefix to the
  same staging logical server. Keep the disposable guest's permissions
  limited to its own ingest area when guest upload is used. Keep
  protected-copy promotion and independent recovery identities off
  the guest. Configure a private `controller.backup_staging` directory
  for readback. The cold-restore candidate also requires an artifact
  lifetime of at least ten minutes and long enough for VM boot and install.
  [Wasabi backup isolation](WASABI_BACKUP_ISOLATION.md)
- Select a completed, verified `server.backup` operation for that exact
  logical server and environment in the staging database. Record its
  backup ID, source data generation, and each manifest object's exact
  version, size, and SHA-256. Check that it covers the last start before
  the server was destroyed. A supervised Wasabi promotion receipt is
  useful recovery evidence and does not serve as the `server.backup`
  operation ID required by `restore_backup_id`.
- In the staging server's reference profile, pin the region, plan, OS,
  bootstrap, Paper bundle, and readiness checks. Set both
  `capacity_limit` and `capacity_group_limit` to `1`. Use a dedicated
  staging capacity group and keep destroy disabled. An operator should
  account for every existing VM and outstanding create in that scope
  before admitting the rehearsal. An unresolved create occupies the
  slot until reconciled. [Reference profile fields](CONFIGURATION.md#reference-lifecycle-profile)

#### Run the offline preflight

From the candidate checkout, run the following with a local copy of the
staging YAML that uses fictional hosts, a scratch database path, and
credential reference names without credential values.

```sh
go run ./cmd/config-check validate ./staging.preflight.yaml
go test -count=1 ./internal/store -run '^(TestConcurrentAdoptionAndCreateShareAtomicCapacity|TestCapacityR5ReserveScanAndLimits)$'
go run ./cmd/protocol-check
```

Confirm that the only configured server is in staging, the selected
Wasabi profile requires version IDs, and both VM limits are exactly one.
`config-check` validates config shape, references, and safety rules without
opening the store or contacting providers. The store tests exercise
synthetic capacity reservations. Neither check proves an empty
Vultr account, effective Wasabi permissions, readability of a backup, or
a reachable proxy. Keep those as separate evidence for the approved
rehearsal. The current reference profile uses `join_mode: none`. Keep
its lifecycle configuration separate from the staging proxy wiring
until the lobby integration provides that connection.

#### Collect one staged wake trace

| Step | Evidence to record | Availability |
| --- | --- | --- |
| Offline preflight and private lobby routing | Config-check output, pinned staging build and config revisions, staging hostname, bound listener and fallback. Confirm an ordinary lobby-only join does not request a wake in the integrated candidate. | Offline config checks and plugin fixtures are available now. Player routing needs an approved isolated staging run. |
| Request Survival | Join through the staging hostname. If the candidate implements the opt-in `/server survival` alias, use it with a second tester while the first is waiting. Record one wake identity, one accepted operation ID, and the lobby waiting-session evidence. | Wake initiation and coalescing require OpenCode's integration. [Wake UX acceptance cases](MINECRAFT_WAKE_UX.md#what-to-prove-offline-first) |
| Create one fresh Vultr VM | Confirm the durable capacity reservation before dispatch. Record the controller resource key and the exact provider instance ID. Reconcile an ambiguous create reply with that key. The accepted trace contains one create. | Same-key replay and lost-create recovery have scripted evidence. An actual Vultr create requires separate approval and the staged integration. |
| Restore the verified world | Match the selected backup ID and manifest versions to the staged reads. Record successful byte count and SHA-256 verification, restore checks, and a known world marker for the new instance. | Provision-time restore depends on [draft PR #683](https://github.com/amibamae/gameserver-controller/pull/683). Its Linux fixtures use scripted hosting and storage. |
| Verify Paper and Velocity | Record the succeeded operation and ready server for the exact new instance and known data generation. Record a fresh Paper readiness result and a successful Velocity ping to that instance's private backend. | Running-controller wake checks and end-to-end routing depend on the staged candidate. |
| Transfer one eligible connection | Record the move only after both checks pass, with the opaque connection still on the staging lobby and waiting for that world. A disconnected or replaced connection must stay untouched. | Connection binding has offline tests. Hostname or alias through restore and transfer remains an integration test. |

For the reconnect case, have the second tester disconnect and reconnect
to the staging lobby before the new backend is ready. The first tester
must move only when ready evidence is current. The replacement
connection must receive no transfer from its old waiting request.

#### Abort and clean up manually

Stop new staging wake requests and keep testers on the staging lobby if
capacity is unaccounted for, a create reply is uncertain, the backup identity
or bytes do not match, or readiness, ping, or connection eligibility fails.
Preserve the controller database, operation ID, provider resource key,
backup manifest evidence, and relevant redacted logs. Reconcile the original
operation and the exact provider instance before any retry. Keep the
verified Wasabi backup intact.

After reconciliation, the operator can approve manual cleanup of the
identified **staging** VM. Match its provider ID, staging ownership, and
resource key before removing it. Confirm the provider reports the VM absent
and the billing entry ended, and reconcile the recorded capacity before a
new wake. Remove only the temporary staging route and any staging artifacts
covered by the cleanup. Record the outcome with the original operation so
a later operator can tell whether the slot is safe to reuse.

### Cut over separately

Use [Controller setup](CONTROLLER_SETUP.md) and the
[always-on host rebuild guide](ALWAYS_ON_HOST_RECOVERY.md) for the reviewed
Debian install or a replacement host. Prepare and verify off-host backups of
the lobby world, proxy configuration, and any existing production controller
state. Pin the candidate versions, check the credential scopes and private
bridge/backend reachability, and keep the old proxy/lobby route available
until the switch is verified. Never promote the staging database, staging
keys, or throwaway world into production.

During a maintenance window, move a test player first. If a backup cannot be
verified, readiness or routing fails, or a provider action is uncertain,
stop new wakes, return players to the known-good lobby or restore the prior
route, and reconcile the identified backend before any retry or cleanup.
Do not auto-enable idle retirement as part of the cutover.

This is a deployment sequence, not evidence that lobby-triggered restore
and transfer have passed on a live provider.
