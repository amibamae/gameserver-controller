# Configuration and Secret References

**Status:** The v1 configuration validator is implemented in `config-check`. It checks files without loading runtime settings or resolving provider credentials.

## Validate a file

```sh
go run ./cmd/config-check validate configs/controller.example.yaml
```

The command accepts one YAML document, rejects unknown fields, checks references and safety rules, and prints a validation summary. It does not read secrets, open the configured state-store path, contact providers, or start operations.

The example uses fictional adapter profiles and named systemd credential
references; it contains no credential values. It defines a production boundary
but includes only a staging test-server profile, so you do not have to adopt a
live production server into controller-managed inventory.

## Read-only controller diagnostics

Run `controller doctor --config PATH` to validate a controller configuration, including any
adjacent `adapters.d/` profiles. Without `--config`, the doctor uses a nonempty
`CONFIG_PATH`, then `configs/controller.example.yaml` relative to the current directory.
These defaults apply only to `doctor`; `serve` still requires an explicit `--config`.

The command prints a JSON array of diagnostic results. It exits nonzero if any result is
an error. If systemd provided `CREDENTIALS_DIRECTORY`, the doctor checks the directory
metadata without reading credentials or changing permissions. Without that variable, it
reports that it skipped the check. It does not start the controller, open its state store,
or probe any local or remote integrations. A passing result does not prove that the
running service is healthy.

## Version 1 shape

The validator requires `schema_version: 1`, local controller mode, a bbolt state-store path, bounded operation timeouts and retry defaults, and enabled local audit.

Adapter profiles use one of five protocol categories: `hosting`, `storage`, `execution`, `game`, or `integration`. Their IDs must use the matching category prefix. Each server points to an existing environment and hosting, storage, execution, and game profile. Integration is optional.

### Reference lifecycle profile

The optional `servers[].lifecycle.reference` block pins the choices the controller may use for deployment. Give each profile:

- `provider`, `capacity_group`, `capacity_limit`, and `capacity_group_limit` for durable capacity accounting.
- `region_id`, `plan_id`, `os`, and `bootstrap` for the selected host and pinned bootstrap artifact.
- `game_release_id`, `release_channel`, `artifact_uri`, `artifact_checksum`, `unit_id`, and `execution_profile` for the selected release and execution unit.
- `readiness_check_set_id` and `required_checks`. Each check names its `check_id` and `check_version`.

Use the protocol objects for `os`, `bootstrap`, and `artifact_checksum`, including exact artifact digests. Keep credentials in the configured secret-reference mechanism. The deployment pins and server adapter bindings come from the operator's configuration.

Reference profiles use `join_mode: none`, except with a [`recover` block](#reference-recovery), which needs `join_mode: proxy`. For `server.define`, use the server's configured hosting and storage adapter IDs as `hosting_profile` and `storage_profile`. Use the same release channel and execution profile as `lifecycle.reference`.

A successful provision starts the game and records readiness. To start that server again, first use the normal graceful stop path. The controller checks the attached instance, installed release and execution unit against the retained typed provision result before it plans a stop or start. Keep that result while its instance remains attached.

Removing the reference profile disables lifecycle submissions and replays for that server. If a provider create was interrupted before the controller could record the result, the controller retains the operation's lock and suspends reconciliation for operator review.

### Existing staging Proxmox guest

For the offline `controller staging-attach` command, configure
`staging_attachment` under one server in a dedicated staging configuration.
Keep `production_backup_access: none` on that environment. Use a separate
staging database with a completed logical-server definition. Select a
declared-only Proxmox hosting profile and trusted process profiles for
execution and game observations. The controller supplies only the configured
process environment and rejects `CREDENTIALS_DIRECTORY` and secret references
on those profiles. Keep observer arguments and environment values free of
credentials. Their working directory defaults to the configuration directory,
and their shutdown timeout defaults to 5 seconds. Leave `network`, the
integration adapter, and `lifecycle.reference` unset on this server.

```yaml
    staging_attachment:
      endpoint: https://pve.example.invalid:8006
      node: staging-node
      vm_id: 101
      vm_name: rehearsal-paper
      unit_id: paper-staging.service
      release_id: paper-staging-1
      proxmox_token_ref: systemd-credential://proxmox-staging-audit
```

Pin the game release in `controller.release_manifest` and use a separate
Proxmox inspection credential for the guest. See the
[staging attachment procedure](MINECRAFT_STAGING.md#record-an-existing-staging-guest)
for the preview and confirmation.

Use `controller staging-attach --status --config PATH --server ID` to inspect
the saved evidence while the VM is offline. The JSON reports `status: recorded`,
the saved VM, unit, release, release-description SHA-256, and the original
verification time. The command reads the existing staging database without a
Proxmox credential, guest observer, or release manifest file. It refuses a
database that contains records for another environment. If the staging
controller holds the database open for writing, retry after it releases the
lock. Run status by itself, with the same staging configuration and server ID.

### Reference backup profile

The optional `servers[].lifecycle.reference.backup` block enables `server.backup` for that server, using exactly one trusted offline profile:

```yaml
      reference:
        # ...deployment pins as above...
        backup:
          profile_id: offline-v1
          storage_container: paper-backups
          world_format: anvil          # optional, at most 200 characters
          data_sets:
            - {data_set_id: world, relative_paths: [world], required: true, maximum_bytes: 1073741824}
          validation_checks:
            - {check_id: paper.level-dat, check_version: "1"}
```

- `profile_id` is the only value a `server.backup` request may name in `backup_profile`. A request for any other profile is refused before it reaches an adapter.
- The storage adapter is the server's configured `storage` adapter. Its ID is also the backup's storage profile ID.
- For the built-in Wasabi adapter, set `wasabi.storage_profile_id` to the storage adapter ID, `wasabi.environment_id` to the server environment, and `wasabi.container` to `storage_container`. Backup keys start with the URL-escaped logical server ID followed by `/`. The configured `wasabi.key_prefix` must cover those keys. The controller supplies the configured access key references only for the active backup upload and readback. In each reference, set `permission_scope` to include `storage.backup.read` and `storage.backup.write`. Limit the actual provider permissions to the intended bucket and key prefix.
- Each data set lists 1-128 relative paths below the game data root, with no empty, `.` or `..` segments. `maximum_bytes` bounds its capture stream. List 1-64 data sets and 1-64 validation checks. The data set IDs must match the game adapter's `game.data.describe` declaration for the release.
- The game name and version come from the signed release manifest entry for `game_release_id`.
- Backup submit and replay require both the `server.backup` and `storage.backup.write` scopes for the logical server ID and its environment. The controller selects the storage destination from the trusted server profile.
- Backups are offline. A ready server is saved and stopped before capture. It is started again after the backup is validated unless the request sets `resume_after_backup: false`. If the restarted server fails its readiness checks, the backup operation fails and the server is left `degraded`. While its game is running, `server.stop` saves and stops it, and `server.backup` without `resume_after_backup` also captures it. If the game is not running or the instance is down, both fail without changing anything; the controller cannot start a degraded server, so bring the game back on its host first. A stopped server stays stopped.

Backup also needs `controller.backup_staging`, the controller-private directory where streams are staged and checked before a backup is recorded:

```yaml
controller:
  backup_staging:
    path: /var/lib/gameserver-controller/backup-staging
    max_staging_bytes: 4294967296   # total staged bytes, 1-9007199254740991
    transfer_lifetime: 2m           # one stream reference, at most 5m
    artifact_lifetime: 1h           # at least transfer_lifetime
```

A relative `path` resolves against the configuration file's directory. Built-in Wasabi exchanges bounded streams within the controller process. Each game or storage process adapter needs the `local-unix-stream-v1` transport. Offer it through `process.stream_socket_root` (see [Adapter implementations](#adapter-implementations)). Startup requires the process adapter to advertise the streamed capabilities.

### Reference destroy

`server.destroy` is off unless the reference profile sets `allow_destroy: true`. It needs the backup block above, because each destroy must name a verified offline backup of the server's current data generation:

```yaml
      reference:
        # ...
        backup:
          # ...
        allow_destroy: true
```

- The hosting adapter must advertise `hosting.instance.destroy`. Startup fails if it does not.
- A request names `expected_instance_ref`, `verified_backup_id`, `backup_profile` and `approval_id`. `backup_profile` is the server's storage adapter ID. The backup must be a completed offline `server.backup` of the current instance and data generation, and the server must not have been started since that backup, even by a start that failed. With `wasabi.require_version_ids`, every backup object must carry a version ID.
- `approval_id` names an approval granted locally with `controller-setup approvals grant` for this exact plan: the server, its current instance and data generation, the backup and its storage profile. Planning refuses a request without a matching approval before any adapter call. The controller checks the approval again immediately before the provider call and binds it to the operation, so no other operation can use it.
- The server must be stopped or failed. Submit and replay need the `server.destroy` scope for the logical server ID and its environment.
- Destroy is final for a reference profile in 1.0.0 unless a staging or testing server opts in to [provisioning from a backup](#provision-a-destroyed-server-from-its-backup). The workflow re-provisions a destroyed server only when that provision restores a verified backup. Without the option, the controller refuses `server.provision` for a destroyed reference server, with or without `restore_backup_id`, before any adapter call. Keep the verified backup: it is the server's data after destroy.

### Reference restore

`server.restore` is off unless the reference profile has a `restore` block. It needs the backup block above, because a restore reads a verified `server.backup` of the same server back from its storage adapter:

```yaml
      reference:
        # ...
        backup:
          # ...
        restore:
          compatibility_check_ids: [paper.world-format]
          restore_check_ids: [paper.level-dat]
```

- `compatibility_check_ids` lists the checks `game.compatibility.check` must report compatible for the configured release. `restore_check_ids` lists the checks `game.restore` must report passed. Each list has 1-64 unique entries of 1-200 characters.
- The game adapter must advertise `game.compatibility.check`, `game.restore` and `game.restore.inspect`. Startup fails if it does not.
- The controller reads each backup object back with `storage.object.get` into private staging, using only the read-scoped storage references, and streams it to `game.restore`. With `wasabi.require_version_ids`, every backup object must carry a version ID.
- The profile never claims the target data is empty, so every request sets `replace_existing_data: true` and names an `approval_id`. The approval is granted locally with `controller-setup approvals grant` for this exact plan: the server, its current instance and data generation, and the backup. Planning refuses a request without a matching approval before any adapter call. The controller checks the approval again immediately before `game.restore` and binds it to the operation, so no other operation can use it. If the approval was revoked or expired after planning, the operation moves to `needs_operator` with `core.safety.precondition_unmet` before any write.
- The server must be stopped or failed. After every restore the controller checks that the exact execution unit is still stopped. The answer must be recorded within 60 seconds after `game.restore` finished. Otherwise the restore fails, because a game process from before the write could save its old world over the restored one. See [Restore: the unit check](OPERATOR_OPERATIONS.md#8-restore-the-unit-check) for the error codes and what to do.
- `start_after_restore: true` starts the unit after that check and runs the provision readiness checks afterwards. With `false`, the default, the server stays stopped. Submit and replay need the `server.restore` scope for the logical server ID and its environment.

### Reference recovery

`server.recover` restarts an unhealthy game on its existing instance. It is off unless the reference profile has a `recover` block:

```yaml
    network:
      join_mode: proxy
      proxy: integration.velocity
      # ...
      backends: [{id: paper-main, port: 25565}]
    lifecycle:
      reference:
        # ...
        recover:
          health_check_ids: [paper.tick-health]
          grace_period_seconds: 30
          max_attempts: 2
          window: 6h
          cooldown: 30m
```

- `health_check_ids` lists 1-64 unique checks that `game.health.check` must run. `grace_period_seconds` (1-600) is how long the unit may take to stop cleanly, and must be shorter than `controller.defaults.operation_timeout`.
- `max_attempts` (1-10) limits the recoveries within `window` (at most `168h`). `cooldown` is the shortest time between two recoveries and cannot be longer than `window`.
- The server must use `join_mode: proxy` with exactly one backend, and no other server may use that backend ID on the same proxy, even through another adapter with the same `proxy_instance_id` or a wake route. The game adapter must advertise `game.health.check`, the execution adapter `execution.unit.restart`, and the proxy adapter every capability its [network profile](#network-profile) needs. Startup fails if any of these is missing.
- The controller restarts the game only if the health check reports it `unhealthy` or `degraded`, so a check that only warns is enough. It drains the proxy backend, asks for a confirmed save, restarts the unit once without force, checks readiness, and then registers the backend again. If it stops after the drain, the backend stays drained.
- If the controller loses the reply to the drain, save, restart or registration, it does not send that step again. Unless it can prove the result, the operation moves to `needs_operator`, which keeps the server locked. If a check that follows the restart ends without a definite answer, for example because the controller stopped, the controller repeats that check, unless `controller.defaults.retry_limit` is used up (a limit of 0 allows no repeat). Then the operation moves to `needs_operator` and the backend stays drained. An adapter error fails the recovery without a repeat. A repeated readiness check must also be answered within 30 seconds of every observation in it, including each check result; a slower answer fails the recovery and the backend stays drained.
- A normal controller stop during a check before the drain fails the operation and changes nothing. A controller crash there moves it to `needs_operator`, which keeps the server locked although nothing was changed.
- A recovery that fails after the drain can leave the server `degraded` with a game that then becomes healthy. Recovery then refuses it because the game is healthy. The same happens if the proxy rejects the drain and the game then heals by itself. The game keeps running. To bring the server back, drain the backend at the proxy if it is still registered, run `server.stop` with `drain: false`, then `server.start`, and register the backend again. If the game rejects the save, that stop leaves the server `failed`, and no operation accepts a `failed` server that has `recover` enabled.
- A recovery must finish within 15 minutes of its request, because the readiness assertion for the proxy expires then. The controller refuses to start the drain unless `grace_period_seconds` plus two minutes are left. Slow adapter calls after that can still run out of time, which leaves the backend drained.
- `recover` cannot be combined with `backup` or `restore`, and therefore not with `allow_destroy`: those operations need the proxy drained first, which is not integrated yet. For the same reason `server.stop` is refused unless the request sets `drain: false`. Drain the backend at the proxy first. `server.start` does not register it again, so register it at the proxy afterwards.
- The controller does not register the backend after `server.provision`. Register it with the proxy first: recovery is refused at the drain, before any save or restart, while the proxy does not know the backend.
- Keep the clocks of the controller, game, execution and proxy hosts synchronized. The controller compares their observation times.
- Submit and replay need the `server.recover` scope for the logical server ID and its environment. No approval is used.

This path is tested offline only, with scripted game and execution adapters and a loopback proxy bridge. It is not part of the [1.0.0 profile](PROTOCOL_1_0_PROFILE.md) and has not run against a live server.

### Provision a destroyed server from its backup

A staging or testing server can opt in to replacing its destroyed instance with a fresh one that holds its last backup. The option is off by default, and configuration validation refuses it in a production environment:

```yaml
        restore:
          compatibility_check_ids: [paper.world-format]
          restore_check_ids: [paper.level-dat]
          provision_from_backup: true
```

- Send `server.provision` with `restore_backup_id`, the operation ID of the `server.backup` to restore. The controller never picks a backup itself, and a destroyed server cannot be provisioned without one. Submit and replay need only the `server.provision` scope. No approval is used.
- The backup must be a completed, verified `server.backup` of this exact server and environment, hold the data generation the server had when it was destroyed, and have no later start. This request therefore cannot roll a world back; an older backup needs an approved `server.restore`.
- Before the provider create, the controller checks compatibility and reads every backup object, by its exact version when it has one, into private staging. It verifies the recorded size and SHA-256. It also checks that a capacity slot is free. If a read or check is refused, the operation fails, the server stays `destroyed`, no capacity is reserved, and a new request can try again.
- The server then moves through `provisioning`, `preparing`, `restoring`, `starting` and `validating` to `ready`. The game's unit is started only after `game.restore` reports every configured check passed. The restored world gets a new data generation ID.
- A lost provider create reply is reconciled by the same resource key as any other provision. It is never sent twice, and a restart during the lookup repeats only the lookup.
- If other operations take the last capacity slot between that check and the create, the operation fails with `core.workflow.dispatch_guard_failed`. No instance is created, but the server is then `failed`, and no operation recovers it yet.
- `controller.backup_staging.artifact_lifetime` must be at least `10m` with this option, and longer than the whole time from reading the backup to restoring it, including the instance boot and bootstrap. If the staged bytes expire first, the operation fails with `core.restore.readback_unusable` after the instance exists.
- If the operation fails after the instance was created, for example because the game adapter rejected the restore, the server is `failed`, and the instance and its capacity stay. The controller neither deletes the instance nor provisions another one, and it has no operation that recovers such a server yet. A person must resolve the instance at the provider. The backup is not changed.
- Stopping the controller while it waits for the instance to boot or inspects it can end the operation the same way. Do not restart the controller between the provider create and `ready`.
- If the outcome of `game.restore` stays unknown, the operation moves to `needs_operator`, which keeps the server locked. A local operator who finds the exact restore execution at the adapter can [have it checked and resumed](HELD_PROVISION_RECOVERY.md).
- Turning the option off while such an operation is unfinished also moves it to `needs_operator`. Turning the option on again does not resume it by itself; an operator must also record a [resume decision](HELD_PROVISION_RECOVERY.md).

### Signed release manifest

A reference profile takes its artifact pins only from a signed release manifest. It never takes them from an adapter's own `game.release.describe` output. Configure the manifest and the keys allowed to sign it:

```yaml
controller:
  release_manifest:
    path: releases.json
    trusted_keys:
      - {key_id: release-2026, public_key: "<base64 Ed25519 public key>"}
```

`path` is a local file, resolved against the configuration file's directory when it is relative. Each `key_id` matches `[A-Za-z0-9._-]{1,64}` and is unique. Each `public_key` is the standard base64 encoding of a 32-byte Ed25519 public key.

The file is a JSON envelope:

- `manifest` holds `format: gameserver-controller.release-manifest.v1` and a `releases` list of `game:release-describe-output` documents.
- `signatures` lists `{key_id, algorithm: ed25519, signature}` entries.

Each signature is over the RFC 8785 (JCS) canonical form of `manifest`. The controller does not start when:

- no trusted key signed the manifest;
- a release fails schema validation; or
- a reference server's `game_release_id` is not in the manifest for its game adapter.

Provisioning accepts a `game.install` result only when it reports exactly the manifest's pinned artifacts and checksums.

### Network profile

A server may add a `network` block saying how players reach it. It follows the [network profile requirements](../protocol/adapters/integrations.md#6-network-profile-requirements) in the protocol. Without the block the join mode is `none`.

| `join_mode` | Required settings |
|---|---|
| `proxy` | `proxy`: an integration adapter such as `integration.velocity`; `backends`: at least one |
| `direct_dns` | `dns`: an integration adapter such as `integration.cloudflare-dns`; `join_hostname` |
| `none` | Nothing else may be set |

Each proxy backend has an `id` (the proxy server name), a `port`, and an `address_mode`:

- `instance_ip`: the proxy connects to the instance's current public IP from the hosting provider.
- `hostname`: the proxy connects to `hostname`, a managed DNS name kept pointed at the instance, so an IP change only updates DNS. This also requires `dns`.

```yaml
network:
  join_mode: proxy
  proxy: integration.velocity
  dns: integration.cloudflare-dns   # only needed for hostname backends
  backends:
    - id: paper-main
      address_mode: hostname
      hostname: paper-main.backends.example.com
      port: 25565
```

To give every backend its own domain from one naming scheme, set `backend_hostname_template` instead of per-backend hostnames. It must contain `{backend}` and may also use `{server}` and `{environment}`. Backends then default to `address_mode: hostname`, and setting `hostname` by hand is rejected so every name follows the scheme:

```yaml
network:
  join_mode: proxy
  proxy: integration.velocity
  dns: integration.cloudflare-dns
  backend_hostname_template: "{backend}.{environment}.mc.example.com"
  backends:
    - id: paper-main        # paper-main.production.mc.example.com
      port: 25565
    - id: paper-creative    # paper-creative.production.mc.example.com
      port: 25566
```

Every backend hostname, from a template or set by hand, must be unique across all servers in the file, and must lie inside the DNS adapter's zone. Backend IDs must also be unique among servers that share one proxy, because the proxy knows backends only by ID.

#### Backend DNS policy (design decision, not implemented)

Do not publish disposable backend addresses in public DNS by default. Backend hostnames are optional and independent of the player join hostname: a public Velocity or lobby name can stay in public DNS while the backends use IPs or private names. Public backend record management remains an explicit opt-in. This policy does not change the existing `instance_ip` address mode, which uses the provider address, or authorize enabling `direct_dns`.

For private deployments, prefer an operator-managed DNS zone reachable only on the LAN or over WireGuard. For example, a private record such as `survival-01.region.example.com` can resolve to the guest's tunnel address. Configure split DNS to send only the private suffix to that resolver, and split routing to send only the needed private networks through the tunnel. The proxy also needs to resolve the private name and reach the tunnel endpoint. Restrict the backend's game port to the approved proxy path; private DNS alone is not access control. Do not direct players to a Paper backend configured for Velocity forwarding.

For the first rehearsal, leave private records under operator control rather than adding a GSC adapter. If disposable VM turnover later makes manual updates burdensome, consider an opt-in private-zone adapter using the existing DNS integration contract. Scope it to the declared zone and exact backend record, reconcile against the current instance, and never fall back to public publication. Before enabling it, verify private resolution and reachability, absence of public backend records, and safe handling of stale records or resolver outages. No new configuration keys, runtime changes, or Protocol 1.0.0 release requirements are introduced by this decision.

With `join_mode: direct_dns`, `fallback_records` is required: the A and/or AAAA values (normally the lobby's address) the join name points at while the server is not ready.

```yaml
network:
  join_mode: direct_dns
  dns: integration.cloudflare-dns
  join_hostname: play.example.com
  fallback_records:
    A: [203.0.113.10]
```

The proxy and DNS adapters a server uses must belong to the server's environment.

The older `adapters.integration` field is still accepted. If it is set together with `network.proxy`, they must name the same adapter.

At startup the controller checks every server's network profile against the adapters it registered (see [integrations section 6](../protocol/adapters/integrations.md#6-network-profile-requirements)). A server whose profile needs a capability that no adapter in its environment advertises is reported and cannot be planned; the controller does not skip or emulate the missing step. Only adapters with `implementation: velocity` or `cloudflare` are bound to an environment, so a declared-only or process adapter cannot satisfy a network requirement yet. The workflows that register backends, move players, and update DNS are not wired yet.

Environments are `production`, `staging`, or `testing`. Production declares `production_backup_access: read_write`; staging and testing may declare `none` or `read_only`, never `read_write`. The validator checks these policy declarations but does not enforce access at the storage service. A server must list verified backup and operator approval as destroy prerequisites. `lifecycle.idle_shutdown` defaults to `15m` when omitted or null; a positive duration overrides it, and `disabled` opts out. The scheduler uses this minimum idle time but is not wired into normal controller startup.

### Scaling and billing

Providers such as Vultr bill each server in whole hours from creation until it is destroyed, so shutting a server down early in an hour saves nothing. Each server may define `lifecycle.scaling`:

```yaml
lifecycle:
  idle_shutdown: 15m                   # minimum idle time before shutdown
  scaling:
    billing_increment: 1h              # default
    decision_window_start: 53m         # default
    decision_window_end: 55m           # default
    hourly_cost: "0.036"               # optional, provider account currency
    ignore_billing_below_hourly_cost: "0.005"   # optional
```

While a server is running, the controller adds or removes servers only inside the decision window, measured from the start of each hour the server has run (by default from minute 53 inclusive to minute 55 exclusive). When the idle minimum has elapsed inside that window, GSC can plan a shutdown but must not start it before the window closes. At minute 55 it can request shutdown after rechecking the same instance and idle period. A missed decision, returning players, or lost evidence means no shutdown from that plan. Starting a server when none is running is never delayed, because players are waiting. If `hourly_cost` is below `ignore_billing_below_hourly_cost`, the window is ignored and the server scales as soon as it is idle.

#### Planned: vertical auto-scaling and migration target servers

**These options are planned and not yet accepted by the validator.** Adding them to a configuration today makes it fail validation, because unknown fields are rejected. They are documented here so operators can plan for them.

```yaml
controller:
  capacity:
    max_servers: 3               # overall capacity limit (see below)
    migration_targets:
      enabled: true        # default true
      max_servers: 1       # default 1; 0 means no limit

servers:
  - id: example
    lifecycle:
      migration_targets:        # optional per-server override of the controller setting
        enabled: true
        max_servers: 1
      scaling:
        vertical:
          enabled: true         # default false; turns vertical auto-scaling on for this server
          plans:                # plan ladder, cheapest first
            - vc2-1c-2gb
            - vc2-2c-4gb
            - vc2-4c-8gb
```

A **migration target server** is the new server a migration moves to. It runs alongside the live server until the migration handover finishes: players are handed over from the live server to the migration target, the live server's final backup is verified, and only then is the old server destroyed.

- `migration_targets.enabled` decides whether a migration may start a migration target server alongside the live one. Set it to `false` if you never want a migration target running next to a live server.
- `migration_targets.max_servers` is the most migration target servers that may run at the same time. It is a limit, not an on/off switch: to stop migration target servers entirely, set `enabled: false` rather than changing this number. `0` removes the limit.
- `controller.capacity.max_servers` is the overall capacity limit: the maximum number of managed servers the controller may run at once, **counting every live server and every migration target server that is running alongside one**. Raising `migration_targets.max_servers` does not raise this overall limit. If you run several migrations at once, or expect a migration target to run next to more live servers than your current `capacity.max_servers` allows, raise `controller.capacity.max_servers` so the total (live servers + migration targets) fits, or the migration will be rejected for exceeding capacity.
- `scaling.vertical.enabled` is a separate option that turns vertical auto-scaling on or off for one server. When on, the controller moves the server along its plan ladder through a migration to a migration target server, sizing it for forecast traffic: a scale-up may skip rungs when many players keep joining, so the server catches up in one move, while a scale-down moves one rung at a time (see [core design](CORE_DESIGN.md#vertical-auto-scaling-planned)). Vertical scaling needs migration target servers, so it stays inactive while `migration_targets.enabled` is `false` for that server. A migration is the only case where more than two managed servers may run. The load signals, forecast and thresholds that trigger a move, and their options, are not designed yet.

Manual scaling needs no configuration. An operator schedules a move to any plan with one of three timings: `immediate`, `end_of_billing_period` or `next_start`. A manual move pauses auto-scaling for that server until it completes, and a per-server command can turn auto-scaling off or on, overriding `scaling.vertical.enabled` until the override is cleared. See [manual scaling](CORE_DESIGN.md#manual-scaling-planned).

Shutting down includes stopping the game, backing up, verifying, and destroying the instance. With the default policy, minutes 55–60 are reserved for shutdown execution. A plan expires at minute 60 if shutdown did not start. Five minutes is not a guarantee that shutdown will finish before the billing boundary. Move the window earlier if measured shutdown times need more room; never skip backup verification to avoid another billing increment. The validator checks these settings; the controller runtime does not schedule them yet.

Each server may define `lifecycle.backups.schedule` and `lifecycle.backups.retention`. The defaults are every 9 hours and keep the newest five verified backups. Schedule units are `minutes`, `hours`, `days`, `weeks`, `months`, or `years`; month and year intervals use calendar units, anchored to the original schedule date. If a month lacks that day, the occurrence uses that month's last day and later occurrences return to the original day. Set `keep_last: 0` to retain backups indefinitely. The configuration validator checks this policy, but scheduled execution and retention cleanup are not wired into a controller runtime yet. Cleanup must run only after a new backup is verified and must use the normal exact-object authorization and retention checks.

### One file per adapter: `adapters.d/`

Adapter profiles may live in the main file's `adapters` list, or one per file in an `adapters.d` directory next to the main configuration file. Adding a file adds an adapter, and deleting it removes the adapter. The controller reads every `*.yaml` and `*.yml` file there in name order, so a numeric prefix (`10-wasabi.yaml`, `20-velocity.yaml`) sets the order. Each file holds exactly one profile, in the same shape as an `adapters` entry but without the leading `-`:

```yaml
# adapters.d/20-velocity.yaml
id: integration.velocity
category: integration
implementation: velocity
secret_refs:
  bridge_token:
    secret_ref: systemd-credential://velocity-staging-bridge-token
    purpose: staging proxy bridge token
velocity:
  environment_id: staging
  bridge_url: http://127.0.0.1:25580
  proxy_instance_id: proxy-staging-1
```

The same strict rules apply as for the main file: unknown fields are rejected, and an adapter ID may appear only once across all files. For safety, each file must be a regular file (not a symlink), at most 1 MiB, and not writable by group or others. File names must use lower-case letters, digits, dots, dashes, or underscores. Other files in the directory, such as editor backups, are ignored. `controller-setup install` installs each of these profiles as its own file in the installed `adapters.d` directory.

### Velocity bridge mutual TLS

The loopback HTTP example above applies when the bridge also runs locally
with TLS explicitly disabled. Keep the plugin's loopback guard enabled for
that setup. For HTTPS with mutual TLS, supply these three systemd credentials
in the Velocity profile alongside `bridge_token`:

```yaml
# Additional entries under secret_refs in the Velocity profile
bridge_client_cert:
  secret_ref: systemd-credential://velocity-bridge-client-cert
  purpose: Controller client certificate chain in PEM
bridge_client_key:
  secret_ref: systemd-credential://velocity-bridge-client-key
  purpose: Matching controller private key in PEM
bridge_server_ca:
  secret_ref: systemd-credential://velocity-bridge-server-ca
  purpose: CA bundle for the Velocity bridge server certificate in PEM
```

For a bridge on another host, these credentials and an HTTPS `bridge_url`
are required. Use the bridge's private address, for example
`https://bridge.staging.example:25580` or `https://[2001:db8::20]:25580`.
The server certificate must cover the URL's DNS name or IP address. The
controller verifies the bridge against `bridge_server_ca` and sends the
bearer token only after the peer requests its client certificate. The
bridge requires a certificate chain for TLS client authentication signed by
the CA configured in its `tls.controller-ca-file`. Scope that CA, the controller
identity, and the bearer token to the intended environment. The bridge still
requires the bearer token.

On the proxy, set `bridge.bind` to the approved private interface address
and disable `security.enforce-loopback-bind` only for off-host use. The
plugin requires TLS on that bind. Restrict both IPv4 and IPv6 ingress to the
authorized controller and exclude the bridge from public Velocity ingress.
Keep the client private key in the controller's systemd credential store.
Restart the affected controller or proxy after rotating its loaded TLS
material. See the [bridge transport requirements](PROXY_BRIDGE_API.md#transport-and-authentication).

### Adapter implementations

An adapter profile may set `implementation` to tell the controller runtime to start it. Without `implementation`, the profile is declared for cross-reference checks only and the runtime does not start it. Each implementation's settings go in a block named after it (`wasabi:`, `velocity:`, and so on), and a profile may not carry another implementation's block.

- `implementation: wasabi` builds the built-in Wasabi storage adapter (category `storage` only). The `wasabi:` block holds non-secret settings, and `secret_refs` must define exactly `access_key_id` and `secret_access_key`. A server that uses this adapter must be in the same environment as `wasabi.environment_id`. See [the Wasabi adapter](WASABI_STORAGE_ADAPTER.md) for the meaning of each field.
- `implementation: velocity` builds the built-in Velocity proxy adapter (category `integration`). The `velocity:` block names the `environment_id`, the `bridge_url` of the [proxy bridge](PROXY_BRIDGE_API.md), the `proxy_instance_id` the bridge must report, and an optional request `timeout` (at most 2m). Every profile needs `bridge_token`. Off-host bridges also need the [mutual TLS credentials](#velocity-bridge-mutual-tls). At startup the controller checks the bridge's identity: a different instance or API version stops startup; an unreachable bridge does not, but every proxy call is refused until the check passes. Backends come from the network profiles of the servers routed through this proxy. An `instance_ip` backend looks its IP up from Vultr using the `api_token` secret ref of the server's hosting profile; without one, the lookup fails and that backend cannot be registered.
- `implementation: cloudflare` builds the built-in Cloudflare DNS adapter (category `integration`) for one zone. The `cloudflare:` block names the `environment_id`, the 32-character `zone_id`, and the `zone_name`. `secret_refs` must define exactly `api_token` (a token scoped to DNS edit for that zone). The records it may change are derived from network profiles: each hostname backend's name (`backend_address`), and each `direct_dns` join name (`direct_join` and `fallback`, with `fallback_records`). A Cloudflare profile that no network profile uses is rejected.
- `implementation: vultr` builds the built-in read-only Vultr hosting adapter (category `hosting`). The `vultr:` block names the `environment_id`, and `secret_refs` must define exactly `api_token`. A Vultr profile serves one environment, so servers in different environments need separate hosting profiles. It implements only `hosting.instance.inspect` and `hosting.instance.find_by_resource_key`; it cannot create or change instances. See [the Vultr adapter status](VULTR_ADAPTER_PROGRESS.md).
- `implementation: webhook`, `smtp`, and `ntfy` build operator notifiers (category `integration`). See "Proxy monitoring and notifications" below.
- `implementation: process` starts an adapter executable over [`jsonrpc-stdio-v1`](../protocol/rpc/transport.md). The executable must report the configured adapter ID and category, or startup fails. `env` is the complete environment for the child; nothing is inherited from the controller, so put only non-secret settings there. A process adapter can use the storage byte-stream profile only on Linux with `stream_socket_root`.
  - If the process crashes, misses a deadline, or breaks the protocol, the current call fails and is not sent again; the workflow reconciles a mutating one. A later call starts the executable again with the same settings. The first restart is immediate. After further failures in a row, restarts wait 1 second, doubling up to 1 minute, and calls made during the wait fail without being sent. A mutating call refused this way is still recorded as uncertain, and its operation may need an operator. The series ends once a process has worked for a minute before failing.
  - A restarted adapter must report the same descriptor as at startup; only the order of its versions, permissions, and capabilities may vary. If anything else differs, such as the version after an upgrade in place, the adapter stays disabled until you restart the controller. Declining a stream transport that it accepted at startup counts as a difference.
  - If `path` is a wrapper script, it must `exec` the adapter. Stopping the wrapper does not stop its children, so the old adapter could keep running next to the restarted one.

```yaml
adapters:
  - id: storage.wasabi-staging
    category: storage
    implementation: wasabi
    secret_refs:
      access_key_id:
        secret_ref: systemd-credential://wasabi-staging-access-key-id
        purpose: staging Wasabi access key ID
      secret_access_key:
        secret_ref: systemd-credential://wasabi-staging-secret-access-key
        purpose: staging Wasabi secret access key
    wasabi:
      storage_profile_id: wasabi-staging
      environment_id: staging
      container: example-staging-backups
      key_prefix: server/
      region: us-west-1
      endpoint_url: https://s3.us-west-1.wasabisys.com
      max_object_bytes: 1073741824
      require_version_ids: true
  - id: execution.local
    category: execution
    implementation: process
    process:
      path: /usr/lib/gameserver-controller/execution-adapter
      args: [--profile, local]
      env: [LANG=C.UTF-8]
      start_timeout: 10s   # optional, default 10s, at most 10m
      stop_timeout: 10s    # optional, default 10s, at most 10m
      stream_socket_root: /run/gameserver-controller/streams   # optional, Linux only
```

`stream_socket_root` offers the adapter the `local-unix-stream-v1` byte stream transport. It must be an absolute path to an existing directory that the controller user owns, with mode 0700, and that is not a symbolic link. The adapter may decline the offer; it then keeps the stdio-only transport and hides its streamed capabilities. Leave it unset for adapters that stream nothing.

`config-check validate` also checks the Wasabi, Velocity, and Cloudflare settings with each adapter's own rules and confirms that each process path is an executable file. It never contacts a provider or reads credentials.

### Proxy monitoring and notifications

The controller probes every Velocity bridge it runs and notifies operators when one goes down and when it comes back. The optional `controller.monitoring.proxy` block tunes it; every field has a default:

```yaml
controller:
  monitoring:
    proxy:
      check_interval: 1m    # probe spacing while up (1s to 1h)
      failure_threshold: 2  # consecutive failures that declare an outage (1 to 100)
      initial_backoff: 30s  # delay after the first failure; doubles per failure
      max_backoff: 5m       # backoff cap (at least initial_backoff, at most 24h)
```

Every event is written to the controller log. To also send events elsewhere, add notifier adapters, one file each in `adapters.d/`. Each notifier is bound to one `environment_id` and gets only that environment's events. `events` optionally limits them to `integration.proxy.unreachable`, `integration.proxy.identity_mismatch`, and `integration.proxy.recovered`, and `timeout` (at most 1m, default 20s) bounds one attempt.

| Implementation | Block | Secret (`secret_refs`) | Settings |
|---|---|---|---|
| `webhook` | `webhook:` | `webhook_url`: the full https webhook URL | `format`: `discord`, `slack`, or `json` |
| `smtp` | `smtp:` | `password` | `host`, `port`, `tls` (`starttls` or `implicit`), `username`, `from`, `to` (1 to 20 bare addresses) |
| `ntfy` | `ntfy:` | `access_token` | `server_url` (https, or http to loopback), `topic` |

```yaml
# adapters.d/50-notify-discord.yaml
id: integration.notify-discord
category: integration
implementation: webhook
secret_refs:
  webhook_url:
    secret_ref: systemd-credential://discord-alerts-webhook-url
    purpose: Discord incoming webhook for controller alerts
webhook:
  environment_id: production
  format: discord
```

See [notifications](NOTIFICATIONS.md) for what each destination receives and how to set it up.

Relative state-store paths are resolved against the configuration file by `ResolveStateStorePath`; absolute local paths remain absolute. The validator does not create parent directories, canonicalize symlinks, or stop a separate runtime from opening a path.

### Management API idempotency keys

`controller.idempotency_keys` is required when `management_api.enabled` is
true. The controller uses these installation keys to bind each
`Idempotency-Key` to the actor and request without storing the key itself.

```yaml
controller:
  idempotency_keys:
    active: v1
    versions:
      v1: systemd-credential://controller-idempotency-key-v1
```

`active` names the version used for new operations. Keep every previously
used version and its original credential for the lifetime of the installation,
including when restoring its state from backup. An expired operation can
still leave a tombstone that uses the older key. Add a new version whenever
you rotate the key. Version names match
`[A-Za-z0-9._-]{1,64}`, and each value is a `systemd-credential://` reference to
a credential of at least 32 bytes. Create one with
`controller-setup credentials generate --config <file> --name <credential>`,
which stores 64 random hex characters and never displays them. The controller
refuses startup before adapter registration or operation recovery if a
configured key is unavailable or too short, or a previously used version is
absent from the configuration. Restore the original key to resume recovery.

## Optional log forwarding and bootstrap failures

The controller configuration has no log-forwarding or telemetry settings. The
only monitoring block is `controller.monitoring.proxy`, described above. There
is no VictoriaLogs adapter in the controller runtime, and
`adapters.d/` does not accept one.

The optional VictoriaLogs and Homelable tools are configured outside this
file, are disabled by default, and never block controller or game operation
when they are unavailable. See [observability](OBSERVABILITY.md) and the
[observability lifecycle guide](OBSERVABILITY_LIFECYCLE.md).

When the Debian bootstrap script
(`scripts/bootstrap/minecraft-debian.sh.tmpl`) fails, its `on_error` trap
appends the exit code, line and failed command to
`/var/log/minecraft-bootstrap.log`, writes the exit code to
`/var/lib/minecraft-bootstrap/bootstrap-failed`, logs
`gsc bootstrap failed` under the `gsc-bootstrap` syslog tag, and exits with
the same code. It does not archive any files.

## Secret references

Version 1 accepts references only in the explicit
`systemd-credential://NAME` form. Each reference records a purpose and may
include permission scopes and a version reference. Validation checks syntax;
it does not read the credential, reveal its value, or verify its permissions.
Literal credentials and environment-variable references are rejected. A
reference names a credential loaded for the controller service; it does not
contain or encrypt the credential value.

The `internal/credential` package provides a bounded accessor for named
systemd credentials. The controller runtime uses it for Wasabi adapter
profiles, reading `CREDENTIALS_DIRECTORY` at startup and the values only at
invocation time. Runtime integration must reject missing or unauthorized
credentials, never print resolved values, load them only when needed, and fail
closed. For the initial Debian/systemd deployment, store values as encrypted
systemd credentials and load only the named values needed by the controller
service. Keep credentials out of source control,
bootstrap/user-data, command-line arguments, process environment variables,
release artifacts, operation records, and ordinary logs. Production and
staging storage must use separate least-privilege credentials, with staging
unable to modify or delete production backups. See [secret management](SECRET_MANAGEMENT.md)
for the deployment rules. Validation rejects a shared storage credential
reference across production and staging profiles.

## Privacy filter library

`internal/privacy` provides `FilterLog`, a best-effort denylist that redacts,
line by line, IPv4 and IPv6-like addresses, UUIDs, hex strings of 64 to 96
characters, and padded base64 strings of at least 20 characters. It keeps
line breaks. It does not detect names, email addresses, unpadded tokens or
other identifiers, so its output is not guaranteed free of personal data.

Server data may be shared; player data may not. `privacy.NewFilter` takes the
IP addresses and UUIDs that belong to servers and returns a `Filter` whose
`Apply` keeps those values visible and redacts everything else as `FilterLog`
does. A server IP address matches in any equivalent form, with or without a
port; a UUID matches in either case. `NewFilter` rejects any value that is not
an IP address or UUID, such as a hostname. The filter cannot tell a server
value from a player value by itself: a server IP or UUID that is not passed
to `NewFilter` is redacted.

No controller code calls `FilterLog` or `Filter` yet: notification adapters and controller
logs do not pass through it. See [notifications](NOTIFICATIONS.md) for what
each notifier sends.

## What validation covers

The validator checks document shape, duplicate and unknown YAML fields, IDs,
adapter categories and references, protected credential-reference syntax,
environment and backup-access rules, lifecycle safeguards, and timeout/retry
bounds.

It does not yet check provider endpoints, network destinations, filesystem symlink or traversal policy, runtime authorization, config migrations, or redacted change plans. Passing validation does not authorize an operation.

The initial operation store uses bbolt; SQLite from the earlier proposal is superseded. `controller serve` now builds its runtime from this configuration (see [architecture](ARCHITECTURE.md)); environment-isolation enforcement at the storage service, approval identity, and most provider adapters remain future work. See the [roadmap](ROADMAP.md) for the current Phase 2 gate.
