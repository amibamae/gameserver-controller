# First Minecraft rehearsal: Proxmox and Wasabi

**Status: planned.** This is my first live-infrastructure rehearsal, not a claim that the Proxmox adapter, backup rotation, or automatic outage recovery is implemented. It does not change the [Protocol 1.0 release gate](PROTOCOL_STABILIZATION.md) or replace Vultr as the cloud reference path.

## Scope and order

1. Use the scripted-adapter controller suite for protocol evidence. It needs no provider account or live infrastructure.
2. Manually create one disposable Debian VM on a non-production Proxmox host. Use a synthetic Paper world, an isolated staging Velocity route, and a staging-only Wasabi configuration. Use a dedicated staging bucket or a tightly scoped staging prefix; credentials must not read, write, or delete production data. No Vultr instance, production credentials, public traffic cutover, or automatic VM destruction.
3. Rehearse the workflow under supervision first. Once the controller paths are wired, have it manage Paper on the existing VM: start, verify fresh game readiness before routing, stop safely, and reconcile after a controller restart. Verify Wasabi backup and restore before expanding to controller-driven VM provisioning or deletion. A separate rehearsal is required before relying on the Vultr path.

## From Proxmox staging to an always-on production host

Use Proxmox for the first supervised infrastructure rehearsal. Keep the
current InterServer proxy and lobby serving players until a separate
production cutover is approved. InterServer is an example host, not a
requirement; an always-on Debian VM with enough capacity for the lobby,
Velocity, and the controller can fill the same role.

| Role | First rehearsal | Intended hosted deployment |
| --- | --- | --- |
| Controller | Dedicated Debian staging VM or service on Proxmox, with its own state and credentials | Debian service on the always-on host, with a separate production database |
| Player entry point | Private staging Velocity and lobby, reachable only by testers | Existing public Velocity and Paper lobby; keep them outside the disposable backend lifecycle |
| Game backend | One isolated Debian guest with a throwaway Paper world | One fresh Vultr VM on demand; no paid standby backend |
| World storage | Separate versioned Wasabi bucket or tightly scoped staging prefix | Production storage and credentials isolated from staging; the disposable guest cannot overwrite or delete protected backups |

### Rehearse before switching players

1. Start with a normally launched controller and scripted adapters. Prove that
   overlapping lobby requests and a lost create reply share one durable
   operation without a second create, including across controller restart.
2. Follow the staging attachment steps below for the isolated Proxmox guest.
   Use only lifecycle actions the candidate actually supports. Restore a
   verified, pinned test backup, check for a known world marker, and require
   fresh Paper readiness and a successful Velocity backend ping before a
   test player moves. A disconnect or reconnect invalidates the old transfer.
   Record the candidate SHA and outcomes; keep player identities and secrets
   out of the report.
3. A Proxmox pass does not prove Vultr creation or the hosted network path.
   Before a cloud production cutover, separately approve a capped Vultr
   rehearsal: one disposable VM, a throwaway world, staging-only Wasabi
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
and transfer have passed on either live provider.

## Record an existing staging guest

The first attachment step is a local operator command. It records the already
verified attachment in the staging database and leaves the logical server
unprovisioned. Starting, stopping, backing up, restoring, and routing the
attached guest will need the corresponding runtime integration before the
rehearsal can use those operations.

Use a dedicated controller configuration and database containing only staging
servers from one environment. Keep the required production environment
declaration unused and use a distinct staging environment ID. Define the
logical server through the staging controller and wait for definition to finish.
Prepare the disposable VM manually with the exact name, VM ID, and
`gsc-staging` tag. Its guest must be running and unlocked, with the expected
Paper unit installed and stopped.

Configure two trusted read-only observer process profiles. Run those profiles
under the same staging-only controller account as the attachment command.

- The execution observer advertises `execution.unit.inspect` version 2. It
  reports the named `systemd-unit` as `stopped` and includes the selected
  `release_ref` in its [unit observation](../protocol/schemas/execution/systemd-unit-inspect-output.schema.json).
- The game observer advertises `game.validate_installation` version 1. Its
  [installation result](../protocol/schemas/game/validate-installation-output.schema.json)
  identifies the selected release and reports a verified SHA-256 digest for
  each artifact in the signed manifest.
- Both replies must identify the logical server, staging environment, and
  hosting instance. The instance reference uses `<node>/<vm-id>` as its
  external ID. Each timestamp must describe a fresh observation for that call.

Use a Proxmox API token with only `VM.Audit` on the exact guest (`/vms/<vm-id>`).
Provide it through a named systemd credential to the process running the
attachment command. The Proxmox endpoint must pass ordinary HTTPS certificate
verification. Use the host trust store for a private certificate authority.
Stop the staging controller before confirming so the command can take the
exclusive bbolt lock.

Run the preview and review its target in the staging configuration. The
confirmation binds the configuration pins, signed release, and database path.

```text
controller staging-attach --config staging.yaml --server rehearsal-paper
controller staging-attach --config staging.yaml --server rehearsal-paper --confirm <confirmation-from-preview>
```

A successful confirmation requires Proxmox to report the exact VM and the
execution and game observers to agree on the exact stopped unit, target, and
installed SHA-256 artifact digests. Proxmox is checked again before the local
commit. The record captures what was observed at attachment time. A conflicting
attachment is refused.
Repeating the same confirmed attachment after fresh inspection returns the
original record. The command sends only read-only observations and performs a
single local database write for a new attachment.

### Prepare the dedicated observer command

Build `./cmd/staging-observer` for the guest's Linux architecture. Install it
and its profile only during an approved staging setup. Run the observers as
a dedicated unprivileged guest user with permission to inspect the systemd
unit and read the selected artifacts. Keep the binary, profile, and artifact
directory under administrator control.

Both components use one private guest JSON profile. Copy the target IDs from
the controller configuration and the artifact IDs and SHA-256 digests from
the signed release manifest. The command compares `machine_id` with the
guest's local `/etc/machine-id` before opening the stdio session. Keep the
machine ID in this guest profile and out of controller configuration, logs,
and Git. [systemd machine ID documentation](https://www.freedesktop.org/software/systemd/man/latest/machine-id.html)

```json
{
  "schema_version": 1,
  "classification": "staging",
  "machine_id": "<dedicated guest machine ID>",
  "target": {
    "server_id": "rehearsal-paper",
    "environment_id": "staging",
    "hosting_adapter_id": "hosting.proxmox-staging",
    "instance_id": "stage-node/101",
    "unit_id": "paper-stage.service",
    "release_id": "paper-stage-1",
    "execution_adapter_id": "execution.systemd-staging",
    "game_adapter_id": "game.paper-staging"
  },
  "paper": {
    "root": "/srv/gsc/staging/paper-stage-1",
    "artifacts": [
      {
        "artifact_id": "server-jar",
        "path": "paper.jar",
        "sha256": "<SHA-256 from the signed manifest>"
      }
    ]
  }
}
```

The unit's effective `WorkingDirectory` must equal `paper.root`. Its
`Description` must be `GSC staging release <release_id>`. The observer reads the
unit's loaded properties with `systemctl show` and requires a stopped service
with no queued job, no main or control process, and no pending reload. This
describes the service at observation time. The Paper observer hashes the
specified artifact files beneath the dedicated root. Give it a relative path
for each artifact in the manifest. The observer accepts up to 256 files, with
a 512 MiB limit per file and a 1 GiB total byte limit. [systemctl reference](https://www.freedesktop.org/software/systemd/man/latest/systemctl.html#show%20PATTERN%E2%80%A6%7CJOB%E2%80%A6)

When the controller and the guest are on separate hosts, connect the existing
process profiles to the observers over pinned SSH. Use a staging-only SSH
configuration, a dedicated known-hosts file containing the verified guest
key, and a separate identity for each component. Check that the guest machine
ID and SSH host key are unique to this VM. Verify the host key through the
authenticated staging VM console before adding it to known_hosts. The guest's key entries
should use `restrict` and force the corresponding command. The controller
invokes SSH without a TTY, forwarding, or interactive authentication. Keep
each SSH identity readable only by the staging controller account.
[OpenSSH server options](https://man.openbsd.org/sshd.8#AUTHORIZED_KEYS_FILE_FORMAT)
[OpenSSH client options](https://man.openbsd.org/ssh_config.5)

```text
restrict,command="/usr/local/bin/staging-observer --component systemd --profile /etc/gsc/staging-observer.json" <systemd observer public key>
restrict,command="/usr/local/bin/staging-observer --component paper --profile /etc/gsc/staging-observer.json" <Paper observer public key>
```

For example, point the controller's two adapter profiles at distinct SSH
aliases in its dedicated configuration. Each alias selects the same guest
and the identity for its forced command.

```yaml
adapters:
  - id: execution.systemd-staging
    category: execution
    implementation: process
    process:
      path: /usr/bin/ssh
      args: ["-F", "/etc/gsc/staging-observer-ssh.conf", "-T", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "-o", "ClearAllForwardings=yes", "-o", "ControlPath=none", "gsc-stage-systemd"]
  - id: game.paper-staging
    category: game
    implementation: process
    process:
      path: /usr/bin/ssh
      args: ["-F", "/etc/gsc/staging-observer-ssh.conf", "-T", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "-o", "ClearAllForwardings=yes", "-o", "ControlPath=none", "gsc-stage-paper"]
```

For each alias, configure the guest host and staging observer account, its
own `IdentityFile`, `IdentitiesOnly yes`, the dedicated `UserKnownHostsFile`,
and `GlobalKnownHostsFile /dev/null`. Name the known-hosts entry for the
configured `HostName` or the pinned `HostKeyAlias`. Disable `UpdateHostKeys`
and agent forwarding. Set `IdentityAgent none` to use the dedicated key file. Keep guest and controller clocks synchronized for the freshness
checks.

## Backup layout and retention

- **Routine:** Run a backup every nine hours and before idle shutdown. Both triggers use the same routine pool. Store each consistent capture once under a unique snapshot ID in `backups/`, and retain the newest five verified routine snapshots per world after the pool fills.
- **Latest:** `live/latest.json` points to an exact verified routine snapshot, not a second copy of the world. Record its world, environment, generation and integrity proof. Serialize publication by world and reject stale generations, so a late retry can't overwrite a newer pointer. Protect the current target and any restore in progress from pruning. This is the staging layout, not an instruction to move or replace an existing production `/server` copy.
- **Pre-rollback:** Keep the newest five verified pre-rollback snapshots per world in `pre-rollback/`, separate from routine retention. Before applying a rollback, warn the operator, capture and verify the current world, and stop if that proof is missing. Restore the exact approved snapshot. The rollback does not repoint `latest` to an old object; a subsequent verified routine backup from the restored world can publish the new authoritative generation.
- **Verification before pruning:** Verify the exact uploaded snapshot against its integrity manifest before publication or pruning. Prune only the oldest eligible entries in that pool after a verified replacement exists. If publication or pruning is uncertain, reconcile the exact objects and keep extra copies until safe. An upload acknowledgement, a reachable endpoint, or a successful systemd invocation alone is not proof of a recoverable backup.

## Idle-shutdown backup failure and retry

If the final backup fails or cannot be verified, do not stop Paper or the guest for routine idle shutdown. Keep the disk and previously verified backups, leave `latest` unchanged, and persist a retry with the world, target generation, snapshot ID and next due time. This retry is independent of the regular nine-hour interval and survives controller restarts.

For the rehearsal, retry after 1, 2 and 5 minutes, then every 15 minutes while the failure is transient. Back off rather than starting duplicate concurrent jobs for the same world. After a timeout, reconcile the exact intended upload before attempting another write. If credentials are rejected or the controller cannot verify the target, report the blockage and hold shutdown rather than treating it as a storage recovery.

When Wasabi returns, verify the backup itself. Before resuming shutdown, check that the server is still idle, no player is joining or waiting, and the backup covers the final save. If demand returned or the world changed, discard the old shutdown intent and let a new idle cycle take a fresh final backup. Host emergency shutdown is a separate procedure; routine storage failures do not authorize deletion.

## Acceptance checks

- Promote six verified routine snapshots across both triggers and take six verified pre-rollback snapshots. Confirm the two pools independently keep the newest five, and restore a selected snapshot from each pool into disposable test state. Compare file integrity and in-game markers.
- Interrupt Wasabi access during an idle backup and restart the controller. Confirm the guest and its disk stay intact, the retry survives, `latest` and all ten retained backups remain unchanged, and storage recovery completes without creating a duplicate snapshot or requiring an operator retry.
- Simulate a lost upload response, a late older backup finishing, and a player returning before shutdown. Confirm a retry reconciles the same upload, the latest pointer does not regress, and stale shutdown intent cannot stop an active or changed world.
- Force pre-rollback snapshot verification to fail. Confirm the running world is not replaced and neither pool is pruned. Record the tested commit, observed results and anything still manual.
