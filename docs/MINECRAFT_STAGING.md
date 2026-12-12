# First Minecraft rehearsal: Proxmox and Wasabi

**Status: planned.** This is my first live-infrastructure rehearsal, not a claim that the Proxmox adapter, backup rotation, or automatic outage recovery is implemented. It does not change the [Protocol 1.0 release gate](PROTOCOL_STABILIZATION.md) or replace Vultr as the cloud reference path.

## Scope and order

1. Use the scripted-adapter controller suite for protocol evidence. It needs no provider account or live infrastructure.
2. Manually create one disposable Debian VM on my existing Milky Way Proxmox host. Use a synthetic Paper world, an isolated staging Velocity route, and my existing Wasabi account. Use a dedicated staging bucket or a tightly scoped staging prefix; credentials must not read, write, or delete production data. No Vultr instance, production credentials, public traffic cutover, or automatic VM destruction.
3. Rehearse the workflow under supervision first. Once the controller paths are wired, have it manage Paper on the existing VM: start, verify fresh game readiness before routing, stop safely, and reconcile after a controller restart. Verify Wasabi backup and restore before expanding to controller-driven VM provisioning or deletion. A separate rehearsal is required before relying on the Vultr path.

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

Configure two trusted read-only guest observer processes and run them under the
same staging-only OS identity as the attachment command.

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
