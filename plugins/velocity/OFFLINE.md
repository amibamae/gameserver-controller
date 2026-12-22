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
go test -count=1 -v ./internal/controllerruntime -run '^TestVelocity(ScriptedManagement|ReferenceProvision|Private|Route|Wake|GuestEnrollment|EnrolledInventory)'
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

A port in `config.toml` only limits where the proxy may connect. The controller
publisher must also authenticate to the expected bridge and register that
address for the replacement VM with the existing
[backend PUT](../../docs/PROXY_BRIDGE_API.md#put-v1backendsbackend_id).
The proxy waits at most two seconds for a registration after checking the
successful operation. A warm join requires another registration and ping.

The authenticated bridge reports a pending operation ID only after Velocity
has accepted a provision. The ID is a hint. The publisher checks the
successful operation, configured backup, ready generation, fresh assertion
and active capacity reservation against the controller store. It looks up
the resource key, replacement instance and pinned TLS endpoint in separate
inventory. A management credential cannot register a backend.

The publisher verifies the guest before issuing the PUT, then reads back
the exact non-routable registration. Velocity connects only to the dedicated
controller loopback listener. Each ping and player stream gets a new TLS 1.3
connection to the private relay. The controller verifies the guest's CA,
IP address and exact leaf certificate digest. The guest verifies the controller
against a dedicated client CA and acknowledges it before any game data flows.
A preflight never connects to Paper. The relay can reach only its configured
loopback Paper port. The publisher checks the current binding again after
authentication. A listener never switches to a different VM or generation.

Before probing, the plugin compares the complete instance reference from
the registration with the server, provision result and readiness assertion.
After ping it reads the server again and checks the operation, instance,
generation and readiness expiry. Replacing or draining the registration
invalidates its transfer permit, even if the new address is unchanged.

**Keep the remote rehearsal on hold.** The Linux fixture explicitly starts
`Runtime.ServeVelocityWake` against the built controller. It supplies a
simulated provider ledger, ephemeral test identities and a loopback relay.
The scripted cases substitute store records too.

## Opt-in controller startup and guest enrollment

With management HTTPS enabled, `controller serve` starts a private listener
only when a Velocity adapter has a `velocity.wake` block. Use one dedicated
adapter with a numeric loopback bridge. Set the server's `adapters.integration`
to that adapter and leave `network.join_mode` at `none`. Use the isolated
`staging` environment with production backup access `none`, a Vultr reference
profile, both capacity limits set to one, `restore.provision_from_backup: true`,
destroy disabled and no idle shutdown. Match the plugin's server, backend
and verified backup selection. This fragment uses example values only.

```yaml
# Under the adapter's velocity settings
wake:
  server_id: reference-paper
  backend_id: survival
  backup_id: backup-1
  inventory_adapter_id: hosting.inventory
  enrollment_path: /run/gsc-enrollment/survival.der
  local_port: 25567
  relay_port: 25566
```

* Keep the existing bridge secret references. Add distinct systemd references
  under the adapter's `secret_refs` for `wake_client_cert`, `wake_client_key`
  and `wake_guest_ca`. Use a dedicated staging guest CA. The relay trusts a
  separate controller client CA. Keep the bridge token off the guest.
* Declare `hosting.inventory` as a separate hosting adapter with
  `implementation: vultr`, `vultr.environment_id: staging` and a distinct
  `api_token` reference for read-only access to the same isolated account.
  The provisioning adapter still creates the VM. Complete inventory must
  contain exactly one matching resource-key label and that VM must be active,
  running and healthy. Its ID must match the durable reservation. The
  controller never takes a relay address from the public interface or a label.
* Enrollment is operator-mediated. Generate the relay key on the guest.
  Before signing a CSR, an independent staging issuer must authenticate the
  guest through a separately verified host key or console and confirm the
  reserved VM ID, resource key and private IP. Never approve guest-supplied
  names or addresses on trust. Issue a short-lived server-auth-only leaf
  directly from the dedicated CA with one RFC 1918 or IPv6 ULA IP SAN and one
  URI SAN. Use the following form with each segment escaped by Go's
  `url.PathEscape` and the **creating** adapter ID.

  ```text
  gsc://staging/<hosting-adapter>/<server>/<backup>/<resource-key>/<vm-id>
  ```

* Install the signed leaf on the relay. Atomically publish only that public
  leaf as a single DER file (64 KiB maximum) in a trusted directory writable
  only by the enrollment operator. Keep it outside the guest and proxy's
  control. The controller waits for the file and requires proof of possession
  over mutual TLS. Missing or changed evidence blocks new streams. Removing
  the file does not terminate existing streams. For revocation or rotation,
  stop the route and proxy together, drain connections and remove the old
  registration before reusing the loopback port on 127.0.0.1.

`TestVelocityWakeConfiguredRuntime` requires Linux to build the reference
runtime with local stream adapters. `TestVelocityWakeStartup` uses a resolved
test profile, a temporary store and an HTTP bridge fixture. Enrollment and
inventory tests use ephemeral certificates and an in-memory Vultr transport.
These tests do not issue credentials on a real VM, install the relay, verify
provider permissions or establish private connectivity. Those steps and a
combined live rehearsal require separate approval.

## Enrolled wake through normal startup

Use the enrolled-wake step in [the Velocity workflow](../../.github/workflows/velocity-plugin.yml)
on a disposable Linux runner after preparing the pinned JAR and bridge above.
It builds the shipping controller and the test binary in normal and race modes.
The launcher creates a fresh network namespace, brings up only loopback and
assigns it the synthetic guest address `10.77.0.2/32`. It drops privileges and
clears the environment before running the test. Never add this address to a
host interface. The test refuses a network with a non-loopback interface.

Each route seeds a temporary durable store with a scripted world, a verified
backup and an explicitly approved simulated destroy. The setup controller
then closes. The test launches `controller serve --config` over that store
with destroy disabled and the staging route enabled. A local fault injector
forwards the plugin's requests to the real management HTTPS listener and
drops the first accepted reply. A local TLS inventory fixture reads only the
simulated provider ledger. It never forwards a request. Only the isolated
controller receives its synthetic trust configuration.

Require `TestVelocityEnrolledWake` to pass for `hostname`, `command` and
`alias` on amd64 and arm64, with and without the race detector. Withhold the
guest leaf through the first inventory lookup. Reject early guest contact.
After enrollment, expect four private relay connections (registration, ping
and two players). Shut down the process, reopen its store and match the
replayed Location to the successful operation, restore order, exact object
version and digest. The approval, provider, issuer, world and game peers are
fixtures. This does not authorize an external rehearsal.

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

## Optional real Paper wake

Use the **Velocity plugin** workflow's manual run only after the operator has
accepted the [Minecraft EULA](https://www.minecraft.net/eula) and authorized
temporary isolated servers. Select `paper_eula` for that run. Push and pull
request runs leave it off. A skipped job or passing scripted case supplies no
Paper evidence. Check the commit and both native runner logs for an explicit
`PASS: TestVelocityPaperWake`.

The opt-in step downloads [Paper 1.21.4 build 232](https://fill.papermc.io/v3/projects/paper/versions/1.21.4/builds/232)
and the corresponding Mojang server input before network isolation. The workflow
and test both check SHA-256. The enrolled test's race-enabled controller and
test binaries run unprivileged in a fresh Linux network namespace with only
loopback. Java receives no account credentials. All JVMs use separate temporary
directories. Do not expose these offline-mode listeners on a shared network.

- Create a temporary flat Overworld. Freeze the clock and save its value on
  a scoreboard. Place distinct blocks in Overworld regions (-1,0), (0,0) and
  (1,0), the Nether and the End. Give First and Second different hotbar slots,
  items, counts and ender-chest contents. Grant each the story advancement.
  Query these markers in Paper and stop cleanly. Only the seed sets them.
- Collect the supported game data under `world`, `world_nether` and
  `world_the_end`. Include terrain, external chunks, entities, points of
  interest, world metadata, saved data, player files, advancements and stats.
  Require all five marked regions and both players' files. Exclude session
  locks, settings, datapacks, plugins and executables. The test-only snapshot
  uses sorted, length-prefixed names and bytes with a 4,096-file, 32 MiB cap.
- Before simulated retirement, verify the stored version and exact bytes.
  Restore into an empty directory, compare every captured file byte for byte
  before startup, then run an independent Paper process. Connect both players
  directly over loopback, query the markers and stop that server.
- Use a separate Paper lobby, real Velocity and three synthetic players.
  A hostname join and `/gsc server survival` must share one operation despite a
  dropped 202. Require one simulated create and the selected version and digest.
- Repeat the file comparison in a fresh directory using only the controller's
  `game.restore` output. Start Paper and check all five blocks, the clock and
  scoreboard before reporting the unit running. After transfer, query both
  players' advancements and exact stacks. Require both original connections
  to receive the survival challenge and the reconnected Return client to
  receive a fresh lobby-only challenge.

Save the operation ID, version, digest, file and byte counts, clock, coordinates,
inventory markers, relay count and transfer results from both runner logs.
Hosting, storage, unit management and game adapters are scripted. Passing covers
this bounded Paper 1.21.4 save and offline identities. Large or modded worlds,
online-account migration, provider enforcement and a live rehearsal require
separate evidence.
