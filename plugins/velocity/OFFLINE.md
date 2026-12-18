# Offline Velocity lobby check

Run from the repository root with Go, JDK 21, the existing Gradle dependencies cached,
and a local copy of [Velocity 3.4.0 build 566](https://fill.papermc.io/v3/projects/velocity/versions/3.4.0/builds/566).
The test checks SHA-256 `fb599cbda6a6d01decce5e281f71f51cae7cacffcfafca32a09601f407b0583e`.
The proxy and Minecraft protocol peers listen only on loopback. Use an isolated test
host. The test supplies temporary credentials, a fresh proxy directory, and a
synthetic world. No account, deployed lobby, cloud resource or public listener is needed.

```sh
export GSC_VELOCITY_JAR=/absolute/path/to/velocity-3.4.0-566.jar
test -r "$GSC_VELOCITY_JAR" || exit 1
sh plugins/velocity/gradlew -p plugins/velocity --offline jar test
go test -count=1 -v ./internal/controllerruntime -run 'TestVelocity(ScriptedManagement|ReferenceProvision)$'
go test -race -count=1 -v ./internal/controllerruntime -run '^TestVelocityReferenceProvision$'
```

The harness loads the normal `gsc-velocity-bridge-0.1.0.jar` with its real
entry point, session registry, command listener and management client. The
simulated destination sends the arrival marker. The plugin sends private
progress messages without exposing operation IDs or management errors.

## Staging boundary

Leave `[wake].enabled` off outside this isolated exercise. The test creates
the following inputs in a temporary directory and removes them on exit.

- Use a loopback Velocity bind and bridge listener, a static lobby fallback,
  empty join and forced-host routes, and a dedicated world name absent from
  the static servers. The controller and backend ports target 127.0.0.1.
  The backend is operator-pinned for this exercise. There is no dynamic VM
  endpoint discovery or proof that a remote address belongs to an instance.
- The management token must be separate from the bridge token. Use a temporary
  owner-only file and grant only staging `server.inspect` and `server.provision`.
  Keep the request file immutable and local. It contains one complete
  `server.provision` management request with the configured server ID,
  `environment_id=staging` and the exact configured `restore_backup_id`.
  No chat input can supply these values.
- Use an explicit player UUID allowlist. The harness permits offline identities
  only for local synthetic peers. Offline identities are spoofable. Never use
  that switch for real users or forward a public listener to this proxy.
  Omitting the hostname makes the world command-only. The native alias is
  separately opt-in. Use `/gsc cancel` in the lobby to withdraw a transfer.
- One proxy process shares a pending request. A subsequent join can reuse its
  accepted Location only after rechecking the operation, current server,
  restore, readiness and a new ping. A restart loses the local reference.
  A ready view alone or an unrelated conflict leaves the player in the lobby.
  The controller remains responsible for durable idempotency and reconciliation.

## How the destination is checked

A port in `config.toml` only limits where the proxy may connect. The test
publisher must also authenticate to the expected bridge and register that
address for the replacement VM with the existing
[backend PUT](../../docs/PROXY_BRIDGE_API.md#put-v1backendsbackend_id).
The proxy waits at most two seconds for a registration after checking the
successful operation. A warm join requires another registration and ping.

The controller test checks the accepted operation's active reservation
against the separate simulated provider ledger, including the resource key,
replacement ID and absence of a destroy marker. The test harness then uses
the Go HTTP bridge client. The scripted management tests supply synthetic
inventory instead. The management credential cannot register a backend.

Before probing, the plugin compares the complete instance reference from
the registration with the server, provision result and readiness assertion.
After ping it reads the server again and checks the operation, instance,
generation and readiness expiry. Replacing or draining the registration
invalidates its transfer permit, even if the new address is unchanged.

**Keep the remote rehearsal on hold.** The test harness supplies the
registration and controls the local listener. Outside that harness a trusted
publisher still needs to verify the VM and its private transport before
registering a destination. A Minecraft ping alone cannot authenticate a
remote host. Keep the loopback restriction and never give a disposable guest
the bridge credential.

## Evidence

- **ScriptedManagement** drives a real Velocity process with Java Edition protocol 47
  clients, scripted lobby and destination servers, and a scripted HTTP controller.
  The operation ID is synthetic. This checks routing and refusal behavior only.
- **ReferenceProvision** requires Linux. It reuses the reference controller's
  normal `Build`, durable store, management handler and runner, with process adapters
  and local streams. HTTP uses a test listener so it can drop a reply. This is not a
  controller CLI launch. Vultr, storage, execution, Paper readiness and the Minecraft
  backends are scripted. The setup backs up a synthetic world and destroys only a
  simulated instance. The create count starts after this setup.

Require all three Linux routes to pass. Missing runtime, platform skips or a
scripted pass alone leave the controller integration unverified. Save each
accepted ID, create count, backup ID, object version, SHA-256 and survival login order.

1. With aliases off, `survival.test` and `/gsc server survival` share one local
   in-flight provision. The first accepted reply is dropped. Two identical POSTs
   with one key must yield one Location. Poll that operation and match its target
   and selected backup. An unrelated 409 cannot identify a competing operation.
2. While the poll is held, a third waiter disconnects and rejoins the lobby.
   Require no early destination contact. After the matching ready generation and
   a new status ping, only First and Second can reach survival. The replacement
   sees the native `/server` listing and can still choose `/server other`.
3. On two fresh fixtures, start from the lobby with `/gsc server survival`
   (aliases off), then with the opt-in `/server survival`. Both waiters use the
   command in each case. The hostname fixture also refuses an unknown backup
   without creating a VM. The scripted cases additionally check an unready
   server, stale operation, mismatched request or restored backup, wrong generation
   or instance, missing or expired readiness, future observations and failed ping.
   The proxy rechecks the controller assertion's expiry after the ping and when
   admitting the connection.
