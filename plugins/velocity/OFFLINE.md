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
sh plugins/velocity/gradlew -p plugins/velocity --offline offlineLobbyJar test
go test -count=1 -v ./internal/controllerruntime -run 'TestVelocity(ScriptedManagement|ReferenceProvision)$'
go test -race -count=1 -v ./internal/controllerruntime -run '^TestVelocityReferenceProvision$'
```

The test jar uses the bridge's session registry and proxy operations. Its listener
and management client are test sources only. Never deploy `offline-lobby.jar`.
The harness supplies the candidate endpoint on loopback. It does not discover a real VM.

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
