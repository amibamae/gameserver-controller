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
