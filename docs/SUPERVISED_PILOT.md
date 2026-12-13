# Supervised server pilot

The pilot is a local CLI for inspecting the existing server, running its backup service, and creating a controller-owned Vultr VM under a hard capacity limit. It does not install or replace the existing `minecraft-backup.service` or the script it runs. Neither is stored in this repository; the server setup remains the source of truth.

For my first Minecraft rehearsal without billable cloud compute, use the separate [Proxmox and Wasabi staging plan](MINECRAFT_STAGING.md). This guide describes the Vultr pilot and does not establish Proxmox support.

## Commands and remote effects

- `gsc-pilot status --host <ssh-alias>` makes read-only `systemctl show` calls for `minecraft-vanilla.service`, `minecraft-backup.service`, and `minecraft-backup.timer`.
- `gsc-pilot backup --host <ssh-alias>` prints a dry run. It does not connect to the server.
- The only mutating remote command is exactly `sudo -n systemctl start --wait minecraft-backup.service`.
- Before and after an executed backup, the pilot runs read-only `sudo -n systemctl show --property=ActiveState,SubState,Result,ExecMainStatus,InvocationID minecraft-backup.service`.
- The pilot sends no script path, script body, or custom unit arguments.
- `gsc-pilot history` reads the local audit log and makes no SSH connection.
- `gsc-pilot boot-status --server-id <id> --environment <environment>` reads local timing records and makes no provider API or credential call.
- `gsc-pilot provision ...` defaults to a dry run. It requires an exact Vultr startup-script ID and SHA-256 digest. With explicit confirmation and a systemd credential, it verifies the provider script content, reserves capacity, and creates one Vultr VM with that script attached; it does not claim game readiness.
- `gsc-pilot capacity` reports the policy limit and durable local reservations.
- `gsc-pilot handoff ...` defaults to a dry run that reads only local state. With explicit confirmation, it verifies a new VM by its single-use SSH host key, swaps and pins that key, sends the VM's Wasabi credentials to the pinned key only, and starts the restore. See [SSH keys and the host key handoff](#ssh-keys-and-the-host-key-handoff).
- `gsc-pilot register-ssh-key ...` defaults to a dry run. With `--execute`, it registers the controller's SSH public key with Vultr and prints its key ID.

The SSH account needs non-interactive sudo permission for the pilot's `systemctl show` and `systemctl start --wait` commands.

For an executed backup, pass both flags with the same SSH alias:

```sh
gsc-pilot backup --host <ssh-alias> --execute --confirm-host <ssh-alias>
```

## What counts as success

Do not trust `systemctl start --wait`'s exit code by itself. After the command returns, the pilot reads systemd again. It reports service success only when the new invocation ID differs from the previous one, the unit has reached a completed state (`inactive/dead` or `active/exited`), `Result=success`, and `ExecMainStatus=0`.

The pilot records an unknown outcome and will not retry if the post-run invocation ID is missing, malformed, or unchanged; if the unit remains nonterminal, including still running; or if it cannot read the final state. Inspect the service and its logs before you try again.

The pilot does not stop Paper, restore a world, destroy a server, or install or change the backup service.

## Vultr provisioning

The [capacity policy](../internal/pilotcapacity/capacity-policy.json) sets a source-controlled hard limit of **two controller-owned VMs total**: one production VM and one shared staging/testing VM. An existing live production server may remain unmanaged and does not consume these slots. The policy is embedded in the pilot binary, so a changed limit takes effect only after you edit the source file, validate it, and rebuild the pilot. A limit-only change does not require incrementing `policy_version`; that field tracks changes to the policy rules or document format. The CLI does not accept a policy-file or state-database override.

### Production-like trial and production rollout

The two owned slots support a staged rollout. When validating the cloud path, first use the shared staging/testing slot with the less expensive Vultr plan (separate from the initial Proxmox rehearsal) to validate the intended production setup against disposable or staging data. Keep the existing live production server running and unmanaged during this test. The policy allows one controller-owned VM in each slot at the same time, so the final production VM can be provisioned while the test VM still occupies staging/testing.

After the trial passes, take a fresh backup from the current live server of the world you intend to migrate, verify the backup and its contents, and restore it onto a newly created VM using the more expensive production plan. Keep the existing live server untouched until the new VM is ready and an operator approves the traffic cutover. Only controller-owned VMs count toward the two-slot cap; the existing unmanaged production server does not. You do not need to adopt the old server as part of this rollout.

This is the intended rollout, not a workflow the current CLI can complete. The pilot can provision a VM and attach the reviewed bootstrap, which installs the configured server services and attempts its Wasabi restore. The CLI does not wait for bootstrap completion, verify the restored world or backup artifacts, run game readiness checks, or switch DNS or proxy traffic. The startup-script ID and digest are checked before provider create, but Vultr does not pin script content between that check and VM startup. The `backup --execute` success event proves only that systemd ran the service successfully. Both the first real backup on the isolated test server and the fresh migration backup require a supervised operator handoff.

To change the limit, edit `max_instances_total` and the affected `capacity_groups` in `internal/pilotcapacity/capacity-policy.json`. Leave `policy_version` unchanged for a limit-only change. Run `go run ./cmd/pilot-capacity-check` and `go test ./internal/pilotcapacity ./cmd/supervised-pilot`, then rebuild `gsc-pilot` before using the updated limit; changing the source file does not change an already-built executable.

Provisioning is dry-run by default. For example:

```sh
gsc-pilot provision \
  --server-id pilot-test --environment staging \
  --region <vultr-region-id> --plan <vultr-plan-id> --os-id <vultr-os-id> \
  --ssh-key-id <vultr-ssh-key-id> \
  --startup-script-id <id-from-gsc-bootstrap> \
  --startup-script-sha256 <digest-from-gsc-bootstrap> \
  --firewall-group-id <vultr-firewall-group-id> \
  --controller-ip <controller-public-ip>
```

Before the create, the execute path also checks two things and sends nothing if either fails. First, exactly one ed25519 key among the `--ssh-key-id`s must be the controller's own SSH key, read from its systemd credential. Second, the Vultr firewall group must admit SSH (TCP 22) only from `--controller-ip`. Each create also gets a fresh single-use SSH host key in its cloud-init user data, as described below.

Create the startup script with `gsc-bootstrap upload` first. Record its exact provider ID and SHA-256 digest from the upload result. The dry run prints those values and makes no provider call. The execute path reads the saved script by exact ID, requires its type to be `boot`, hashes the decoded script, and refuses to create a VM if the digest differs. It then includes Vultr's `script_id` in the one-shot create request. Keep the uploaded script unchanged between verification and provider processing; Vultr references the saved script by ID, and the provider API does not pin a content version.

Only after reviewing the dry run, an operator may add `--execute --confirm-create pilot-test@staging`. The command checks the source-controlled policy, durably reserves capacity before provider dispatch, and verifies the returned instance by exact ID and managed label. A confirmed create occupies the slot. An uncertain outcome also occupies it; rerun with the printed `--operation-id` and identical parameters, including the script ID and digest, to reconcile. The pilot never resends an uncertain create. A definitively rejected create releases its reservation.

The provider key is read only through the configured systemd credential reference, defaulting to `systemd-credential://vultr-pilot-api-token`. Execute the command from a systemd-managed process that receives this named credential through `LoadCredentialEncrypted`; do not pass the key in arguments, environment variables, config, or logs. See [secret management](SECRET_MANAGEMENT.md). The repository does not yet include an operator unit or automate credential provisioning, so do not run the billable command until the host-side systemd credential setup has been reviewed.

`gsc-pilot capacity` displays durable reservation state from the current account's `.local/state/gsc-pilot/pilot.db`. The bbolt database is local state and must be backed up and protected like other controller state. Do not delete it to clear an occupied slot; reconcile the provider outcome first. The pilot CLI can explicitly adopt an existing Vultr VM into managed capacity after checking its exact metadata. It does not yet destroy a VM, install Paper, restore a world, configure DNS, or check game readiness. The generic durable `server.destroy` workflow is implemented and fake-tested, but it is not wired into this CLI or a production hosting adapter.

For controller-owned VMs, the local store can record the provider creation timestamp and the time Paper's required readiness checks pass. If Vultr does not return a usable creation timestamp, the pilot leaves that time unknown; it does not substitute the later provider observation time. `gsc-pilot boot-status` uses completed intervals for the same server and environment to show an advisory estimate after at least three samples; it uses the 75th percentile with a 25% safety factor. Progress stays below 100% until readiness is confirmed. With fewer samples, an unmanaged VM, or an unknown creation timestamp, progress is indeterminate. A completed initial boot is historical evidence, not a live Paper health check. Readiness recorded for a non-active VM remains historical and does not show current progress as ready. The first ready timestamp is committed atomically with the successful `server.start` transition and bound to the exact hosting adapter and VM. Older reservations without adapter identity remain usable for capacity enforcement but do not gain automatic timing samples. These measurements stay local. Sharing aggregate averages with a hosted lobby/DNS service remains a separate future opt-in and is never required for local timing.

The current pilot CLI does not yet run the controller's `server.start` workflow. A controller process must use the same local store for its Paper readiness observation to appear in `boot-status`; the command does not infer readiness from Vultr's provider state or from systemd's VM status.

### Updating from an earlier pilot build

Stop all pilot processes before moving state. Earlier builds defaulted to `var/pilot.db` under the working directory and allowed `--state-db` to select another location. Before using `provision` or `capacity` with this build, carry forward the exact database used by the earlier build. For the old default, copy it to the account-state path below and move the original aside; replace `/path/to/account-home` with the home directory of the account that runs the pilot:

```sh
install -d -m 0700 /path/to/account-home/.local/state/gsc-pilot
install -m 0600 var/pilot.db /path/to/account-home/.local/state/gsc-pilot/pilot.db
mv var/pilot.db var/pilot.db.pre-upgrade
```

For an earlier custom `--state-db` path, use that exact source file instead of `var/pilot.db`. If the new account-state database already exists and is different, do not overwrite or combine either database; reconcile the recorded provider instances before choosing the authoritative state. The pilot refuses to use its state path when it finds the old default database in the current working directory. After migration, run `gsc-pilot capacity` and confirm every unresolved or managed VM still occupies its slot. Keep the pre-upgrade copy until the records have been checked.

## Operator handoff

The repository's automated checks and this checklist do not claim that a live backup has been run or that a Vultr VM has been created. This is a supervised handoff, not a live-resource validation report. Provisioning tests use fake providers.

Before you execute:

1. Confirm the SSH alias reaches the intended server and review its host key.
2. Check that the account has non-interactive sudo for the read-only `systemctl show` calls and the exact backup start command.
3. Run `gsc-pilot status --host <ssh-alias>` and review the game, backup, and timer unit states.
4. Run `gsc-pilot backup --host <ssh-alias>` without `--execute`. Review the service and target in the dry-run output.
5. Only then run the command with both flags and the same alias:

   ```sh
   gsc-pilot backup --host <ssh-alias> --execute --confirm-host <ssh-alias>
   ```

6. Review the result and run `gsc-pilot history` as the same local user. If the result is `outcome_unknown`, do not retry; inspect service state and logs through the server's existing process first.
7. After systemd reports success, verify that the expected backup artifacts exist. Then use the existing backup process to check storage and integrity. The `service_succeeded` event confirms the systemd invocation only.

## What the success event proves

The `service_succeeded` audit event records a successful systemd invocation. It does not inspect the backup script, files, object storage, checksums, or world contents. Use the server's existing backup process to verify that a usable backup exists.

The local audit log is `~/.local/state/gsc-pilot/operations.jsonl` with owner-only file permissions. Pilot tests use fake SSH and fake Vultr APIs; they do not run the backup service, create a VM, or connect to a live server.


## Adopt an existing Vultr VM into managed capacity

`gsc-pilot adopt` ports the exact-target and inventory safeguards from the
previous shell registry into the existing Go pilot. It records local ownership
and occupied capacity in the same bbolt transaction used by creation. It does
not import or rewrite the legacy JSON registry, change a provider resource, or
create a durable `server.provision` operation. Logical-server attachment and
production lifecycle migration remain separate work.

Keep deployment values in your local configuration. This example uses
placeholders that you must replace with the exact independently checked target:

```sh
gsc-pilot adopt \
  --server-id '<server-id>' \
  --environment production \
  --instance-id '<existing-instance-id>' \
  --expected-ip '<expected-public-ipv4>' \
  --region '<expected-region>' \
  --plan '<expected-plan>' \
  --os-id '<expected-os-id>' \
  --os-name '<exact-expected-os-name>'
```

The default is a local dry run. It reads no credentials, calls no provider API,
and changes no capacity. To audit the live inventory and commit ownership, add
`--execute --confirm-adopt '<server-id>@production/<existing-instance-id>'`.
Use the existing systemd credential setup described above; never pass an API
token on the command line. The command prints an operation ID before mutation.
If interrupted or if audit completion fails, inspect `gsc-pilot capacity` and
reuse that ID with `--operation-id` and the same exact parameters.

The live check follows all inventory pages, requires a consistent total and
unique IDs, and rejects missing metadata or incomplete responses. It checks
existing active Vultr reservations against inventory, comparing adopted
metadata or the managed create label. Unresolved reservations require
reconciliation first. The requested VM must match the expected ID, IPv4,
region, plan, OS ID, and OS name in both inventory and a direct lookup. A VM
with a controller create label must be recovered through its create operation,
rather than adopted around an unresolved outcome.

The commit applies the current source-controlled total and environment-group
limits atomically with ownership. Concurrent creates and adoptions share those
limits; one provider instance cannot occupy two active adoption slots.
Unmanaged VMs remain outside managed capacity, following the current approved
policy. Inventory reads are observations, not a provider-wide atomic snapshot;
external changes can invalidate an observation and need another audit.

Adoption records presence and metadata, not game readiness, safe backups, or
permission to destroy the VM. It never produces a controller provisioning-time
sample for a VM created outside this controller. Do not replace the live shell
workflow until logical-server migration and equivalent lifecycle behavior have
been tested and deliberately approved.

The supplied legacy scripts remain reference material outside the repository.
The Go implementation uses configurable identities and has no deployment IPs,
provider resource IDs, or literal credentials. Startup-script verification,
SSH-key verification, and the legacy Fabric create flow still need to be
integrated with the versioned bootstrap and durable provision workflow.

## SSH keys and the host key handoff

A new VM needs the Wasabi credentials for its restore. The controller sends them over SSH, so it must be sure it is talking to the VM it just created and not to an impostor at that address. The design is in [protocol hosting section 6.1](../protocol/adapters/hosting.md#61-verifying-a-new-instances-ssh-host-key).

### One-time setup

1. Create the controller's SSH key on the controller host. Run this as root; the private key is stored only as an encrypted systemd credential and never shown:

   ```sh
   controller-setup ssh-key generate --public-key-out /root/gsc-controller.pub
   ```

   To use a key you already have, run `controller-setup ssh-key import --private-key-file /path/to/id_ed25519` instead. The file must be an unencrypted ed25519 key readable only by its owner.
2. Give the public key to Vultr. Either paste it into the Vultr web panel (Account, SSH Keys) and note the key ID, or register it from the program:

   ```sh
   gsc-pilot register-ssh-key --public-key-file /root/gsc-controller.pub --name gsc-controller --execute
   ```

3. Create a Vultr firewall group in the web panel with one inbound rule: TCP port 22 from the controller's IP address, `/32`. Add your game and voice ports as needed. Provisioning refuses a group that admits SSH from anywhere else.
4. Store the VM's read-only Wasabi bootstrap seed key. Scope it by policy to the separate seed prefix. Keep per-instance ingest credentials and the controller's promotion and recovery keys separate from this handoff. See [Wasabi backup isolation](WASABI_BACKUP_ISOLATION.md).

   ```sh
   controller-setup credentials set --pilot --name gsc-pilot-vm-wasabi-access-key-id
   controller-setup credentials set --pilot --name gsc-pilot-vm-wasabi-secret-access-key
   ```

   The Vultr API token can be stored the same way, as `vultr-pilot-api-token`.

### What happens for each VM

- **At provision:** the controller generates a brand-new ed25519 host key in memory and puts it in that VM's cloud-init user data, in the same create request. It stores only the public half. The shared startup script does not change, so there is no extra upload or delay.
- **First connection:** `gsc-pilot handoff` connects only to the address Vultr reports for that exact VM, and accepts only that host key. The login uses a swap-only account that can run a single command: it generates a new host key on the VM, deletes the single-use key and cloud-init's copies of it, prints the new public key, and removes the account.
- **Pinning:** the controller pins the new key and uses only it from then on. It replaces the VM's user data at Vultr, so even the expired key is gone from provider metadata.
- **Secrets last:** only then does it send the rclone configuration, over standard input, to a connection that presented the pinned key. Next it runs the security finalizer and the rclone installer, then waits for `minecraft-restore.service` to finish. It does not start Minecraft.

Any host key that is not the expected one stops the handoff, and nothing is sent. The handoff resumes where it stopped when you run it again with the same operation ID.

```sh
gsc-pilot handoff --operation-id <id-from-provision> --wasabi-region <region>
gsc-pilot handoff --operation-id <id-from-provision> --wasabi-region <region> \
  --execute --confirm-handoff <server-id>@<environment>/<instance-id>
```

Run it from the same systemd-managed process setup as `provision`. It reads the Vultr token, the controller SSH key, and the two VM Wasabi credentials from `$CREDENTIALS_DIRECTORY`.

**If a run is interrupted during the key swap.** The VM may then already have a new key that the controller never received, and every later run stops with a host key mismatch. The swap script writes the new key's fingerprint to the VM console. Compare it in the Vultr web console. If you cannot confirm it, destroy the VM and provision a new one. Do not work around the mismatch.

**Not yet verified on a live Vultr VM:** that Vultr's Debian image applies the cloud-init `ssh_keys` host key from user data when a startup script is also attached, before SSH accepts connections. If it does not, the handoff stops with a host key mismatch and sends nothing.

