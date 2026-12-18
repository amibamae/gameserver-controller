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
3. Obtain separate approval for a capped provider rehearsal using one
   disposable VM, a throwaway world, staging-only Wasabi credentials and
   manual cleanup. Use the separate Debian staging host for this test.
   Verify the restore and routing path, inspect the VM state afterwards,
   and have the operator clean up the identified test VM
   and confirm billing has stopped.

### Prepare an isolated Vultr wake rehearsal

Use a separate Debian VM or bare-metal host for the staging controller,
Velocity, and Paper lobby. Give them their own service identities, config
directories, bbolt database, listener addresses, and credential references.
Leave the live InterServer proxy, lobby, world, and public DNS in service.
Keep the staging player listener private and use a tester-only hostname.
Check the host's bound addresses on both IP families with `ss -lntup`.
Only testers should reach the player listener. Keep management and the
bridge private and restrict the backend listener to the staging proxy.
Use a separate staging trust store. The offline preflight needs no database.
For an approved wake, preserve the staging database containing the original
server, its verified backup and its prior authorized destruction. If that
history is missing, stop. Never fabricate state or substitute a new server ID.

- In staging `velocity.toml`, register the Paper lobby as a static server
  and make it the default destination. Set `routing.fallback` to that
  server and give the bridge a distinct staging proxy ID.
- For the [offline Velocity check](../plugins/velocity/OFFLINE.md), use
  `wake.hostname` for the tester hostname. Leave `routing.join-backends`
  and `routing.forced-hosts` empty. Do not register the wake world as a
  static server. The bridge rejects conflicting routes. Use the fixture's
  allowlisted synthetic players, separate management key and fixed staging
  request. Keep offline identities confined to the local test process.
- **Stop before remote routing.** [#693](https://github.com/amibamae/gameserver-controller/pull/693)
  requires loopback proxy and bridge listeners, local clients and a pinned
  local backend port. Keep wake disabled outside the isolated check. A
  successful local ping cannot establish which fresh VM owns a remote
  endpoint. [#696](https://github.com/amibamae/gameserver-controller/pull/696)
  checks the registered instance against the ready replacement. Its offline
  harness supplies that registration. Before a provider rehearsal, require
  trusted controller publication and an authenticated private connection to
  that exact VM. [Bridge mTLS](CONFIGURATION.md#velocity-bridge-mutual-tls)
  protects the bridge API only. Keep the bridge on loopback when colocated.
  Any separately approved off-host bridge requires both private ingress
  and mutual TLS. Do not relax the wake plugin's loopback checks.
- Use a dedicated versioned Wasabi staging bucket or a separately scoped
  staging prefix. Set `wasabi.require_version_ids: true` and bind the
  adapter's environment, storage profile, container, and prefix to the
  same staging logical server. Keep the disposable guest's permissions
  limited to its own ingest area when guest upload is used. Keep
  protected-copy promotion and independent recovery identities off
  the guest. Configure a private `controller.backup_staging` directory
  for readback. Cold restore also requires an artifact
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
  staging capacity group and keep destroy and idle shutdown disabled.
  Account for every existing VM and outstanding create in that scope
  before admitting the rehearsal. An unresolved create occupies the
  slot until reconciled. [Reference profile fields](CONFIGURATION.md#reference-lifecycle-profile)

#### Run the offline preflight

On the separate Debian host, use a local checkout containing the rehearsal
command. The files below contain a fictional server, placeholder adapter
declarations, credential references and a synthetic backup result. They
are inputs for offline checks only. The required production environment
declaration has no server or adapter assigned to it.

```sh
fixtures=cmd/config-check/testdata
go run ./cmd/config-check rehearsal "$fixtures/rehearsal.yaml" \
  "$fixtures/rehearsal-backup.json" backup-42 generation-7 \
  6d6ca859083580af5ed058010ca79afdbf8b781d9a23dd9cbffaa7871b0c3b35
go test -count=1 -v ./cmd/config-check -run '^TestRehearsal'
go test -count=1 ./internal/store -run '^(TestConcurrentAdoptionAndCreateShareAtomicCapacity|TestCapacityR5ReserveScanAndLimits)$'
go run ./cmd/protocol-check
```

Expect `offline rehearsal inputs match`. The example digest pins the
checked-in JSON with LF line endings. For a proposed rehearsal, use the
following local inputs from a separately reviewed staging plan.

1. Set one server in an environment classified as `staging` with
   `production_backup_access: none`. Set both capacity limits to one,
   omit `idle_shutdown`, and keep `allow_destroy` false. Use Wasabi prefix
   `<server_id>/`, the same storage profile and container as the backup,
   version IDs enabled, and at least ten minutes of private artifact lifetime.
   Each object must fit the Wasabi adapter's `max_object_bytes`. The controller
   stages objects in manifest order and retains them for restore. Set
   `backup_staging.max_staging_bytes` to cover the full set of objects.
   Each read reserves at least one byte until it finishes, so allow an
   extra byte if the last object is empty. The offline check assumes empty
   staging. Before a supervised run, account separately for existing
   artifacts, outstanding reservations and actual free disk space.
2. Export just the `result` object of the selected succeeded, offline
   `server.backup` as a local JSON file (maximum 4 MiB). Confirm the server
   was stopped after backup and its last data generation matches the
   destroyed server. Record the reviewed file's SHA-256 with the operation
   ID and source generation in the independent plan. Preserve those exact
   bytes. A fresh checksum of an untrusted input cannot establish its identity.
3. Run the same command with the sanitized staging YAML, saved result,
   proposed `restore_backup_id`, expected source generation and approved
   digest, in that order. Any nonzero exit stops preparation. These checks
   cover configuration and backup metadata. They never open the database,
   resolve secrets, contact a provider or verify the stored world bytes.

#### Verify the local Paper release before staging

Use the same staging configuration and its independently trusted
[signed release manifest](CONFIGURATION.md#signed-release-manifest).
Take the server JAR's artifact ID from the reviewed release plan. Keep the
local file in a dedicated, administrator-controlled release directory,
separate from restored world data. For example, with these local inputs run

```sh
go run ./cmd/config-check rehearsal-release staging.yaml paper-server-jar ./release/paper.jar
```

Stop on any error. Expect `local artifact matches the signed rehearsal release`.
The command verifies the signature, selects the configured game adapter and
release, checks the exact artifact ID, URI and SHA-256 together, then hashes
the local file with the staging Paper reader (512 MiB maximum). It neither
downloads nor runs the file. This covers one local artifact at check time.
Verify all plugin pins and the installed files separately before launch.
Never take executable JARs from the world backup. Pin the verification key
independently of the release directory. A successful check authorizes no
deployment and does not replace the backup preflight or live approval.

The synthetic backup example above deliberately has no signing identity.
To exercise the release check offline with temporary signing keys and
synthetic bytes, run `go test -count=1 ./cmd/config-check -run '^TestRehearsalRelease$'`.

#### Gates for a separately approved rehearsal

Keep the live InterServer lobby out of the test. Obtain separate approval
before deployment, network probes, using credentials or creating a paid VM.
The [merged restore path](https://github.com/amibamae/gameserver-controller/pull/683)
requires explicit `servers[].lifecycle.reference.restore.provision_from_backup`
in staging. The offline metadata fixture omits this setting. Validate the
final configuration with the selected controller build. Confirm
the trusted release, adapter capabilities, private stream directory, clean
capacity ledger, provider inventory and effective bucket access before
admission. The example hosting declaration cannot create a VM. Require a
staging implementation that can provision and reconcile the exact resource.

**Pin the SSH host identity.** Match the controller resource key, instance
ID and provider-reported address. Authenticate the expected first public
host key through the trusted creation record or authenticated staging
console. Use a dedicated known-hosts file and `StrictHostKeyChecking=yes`.
For the [single-use handoff](SUPERVISED_PILOT.md#ssh-keys-and-the-host-key-handoff),
verify the first pin before the swap, then record the replacement Ed25519
fingerprint and require that pin for subsequent connections. Record public
fingerprints only. Abort on an unknown or changed key, interrupted swap
or ambiguous VM identity. Verify through the console before resuming.
Never trust an address or an unauthenticated key scan on its own.

#### Collect one staged wake trace

| Step | Evidence to record | Availability |
| --- | --- | --- |
| Offline preflight and private lobby routing | Config-check output, pinned staging build and config revisions, staging hostname, bound listener and fallback. Confirm an ordinary lobby-only join does not request a wake in the integrated candidate. | Offline config checks and plugin fixtures are available now. Player routing needs an approved isolated staging run. |
| Request Survival | With aliases off, overlap a hostname join and a second authorized client's `/gsc server survival`. Record two waiting connections and one accepted operation. Follow the HTTP 202 `Location` and match its operation record. | [Bridge tests](../plugins/velocity/OFFLINE.md) share one in-flight provision and replay a lost reply with the same key. The separate [controller concurrency test](https://github.com/amibamae/gameserver-controller/pull/684) sends distinct keys and expects one acceptance and one conflict. |
| Create one fresh Vultr VM | Confirm the durable capacity reservation before dispatch. Record the controller resource key and the exact provider instance ID. Reconcile an ambiguous create reply with that key. The accepted trace contains one create. | Same-key replay and lost-create recovery have scripted evidence. An actual Vultr create requires separate approval and the staged integration. |
| Restore the verified world | Match the selected backup ID and manifest versions to the staged reads. Record successful byte count and SHA-256 verification, restore checks, and a known world marker for the new instance. | Linux tests verify the restored synthetic world and the order of restore, inspection and start. Real storage and world markers require separate evidence. |
| Verify Paper and Velocity | Record the succeeded operation and ready server for the exact new instance and known data generation. Record a fresh Paper readiness result and a successful Velocity ping to that instance's private backend. | The [Linux bridge tests](https://github.com/amibamae/gameserver-controller/actions/runs/50289430268) use scripted Paper readiness and a real Velocity ping to a local test peer. |
| Transfer one eligible connection | Record the move only after both checks pass, with the opaque connection still on the staging lobby and waiting for that world. A disconnected or replaced connection must stay untouched. | Offline tests cover the hostname, explicit command and opt-in alias. A live transfer to the intended VM remains unproven. |

In the offline integration test, hold the backup read during a competing
wake. HTTP 409 alone gives no wake identity. While the server is still
`destroyed`, `last_operation_id` can name the old destroy. Follow only the
matching provision operation for the exact environment, server and backup.
An unknown backup returning the same conflict must end with a bounded
lobby failure and zero creates. Withhold Paper readiness and Velocity ping
individually and check for zero early moves. Match the fresh readiness
assertion and its expiry to the new instance and restored generation.

Test the optional alias separately using two real clients and a simulated provider. With aliases off, preserve Velocity's
native `/server` behavior. With explicit opt-in, repeat the wake
using `/server survival` and verify bare `/server` and unmanaged switches
still reach Velocity. Keep additional runs on simulated infrastructure.

For the reconnect case, have the second tester disconnect and reconnect
to the staging lobby before the new backend is ready. The first tester
must move only when ready evidence is current. The replacement
connection must receive no transfer from its old waiting request.

#### Abort and clean up manually

Stop new staging wake requests and keep testers on the staging lobby if
capacity is unaccounted for, a create reply is uncertain, the backup identity
or bytes do not match, or readiness, ping, or connection eligibility fails.
Preserve the controller database, operation ID, provider resource key,
backup manifest evidence, SSH fingerprint and relevant redacted logs.
Reconcile the original operation and exact instance before retry. Keep the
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
