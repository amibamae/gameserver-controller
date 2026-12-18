# Lifecycle reliability trials

`TestLifecycleReliability` in `internal/controllerruntime` runs seeded,
repeatable lifecycle trials through the normal controller. It is the
scripted-adapter part of the [roadmap's 30,000-cycle
target](ROADMAP.md#current-focus-product-readiness-and-competitive-usefulness).
It is a simulation. It is not provider evidence, a live cold-start rate, a
99.99% claim or evidence of 11-nines durability, and its results must not be
pooled with Proxmox, Vultr or other live results.

## What a trial runs

Each trial is one complete cycle through the same code a deployment runs:
`controllerruntime.Build`, the management HTTP API with an API key, the
durable SQLite store and the workflow runner, with the existing scripted
process adapters from the reference fixture. The harness adds no second
lifecycle implementation and no new adapter.

1. Define, provision and stop a reference server, take a verified backup and
   destroy the VM with an exact-target approval.
2. Wake the server from that backup with `server.provision`, under the
   trial's scenario.
3. Check the safety invariants against the durable store and the scripted
   adapters' call records.

| Scenario | What it does | Expected outcome |
|---|---|---|
| `wake` | Plain wake from the backup | success |
| `wake_repeated_requests` | Resends the same wake 0-2 times while it runs and 1-2 times after it ends (lost 202 replies); replays after the end must not call adapters | success |
| `wake_concurrent_joins` | 2-4 joins with their own keys at once | exactly one accepted, the rest `core.operation.conflict` |
| `wake_interrupted_by_restart` | Holds one of create, instance wait, bootstrap inspect, restore inspect, unit inspect or readiness check; stops the controller, releases the call, restarts and replays the wake | success |
| `wake_slow_dependencies` | Delays the backup read and some of create, wait, restore, unit start and readiness by 50-499 ms each | success |
| `wake_backup_read_fails_then_rejoin` | The backup read loses its reply; that wake fails with no VM, then a new join wakes | success |
| `wake_from_spoiled_backup` | The stored backup is corrupt, missing or from another version | safe refusal, no VM, no restore |
| `wake_from_unknown_backup` | Names a backup that does not exist | safe refusal before acceptance |
| `wake_restore_reply_lost` | The restore takes effect but its reply is lost | success or safe refusal |
| `wake_readiness_unproven` | Readiness never passes | safe refusal; the server never becomes ready |
| `returning_player_after_restart` | Wakes, restarts the controller, replays the wake, stops, then starts again for a returning player | success |

Invariants checked after every trial, whatever its outcome:

| Invariant | Fails when |
|---|---|
| `no_unauthorized_destroy` | any VM destroy happens after the approved one |
| `one_instance_per_wake` | there are more VM creates than accepted wakes |
| `verified_restore_before_start` | a wake starts the game before `restore-backup` and `inspect-restore` succeeded, or inspected another backup |
| `readiness_before_ready` | the server is ready without a succeeded `check-readiness` step |
| `last_known_good_backup_kept` | the named backup is no longer a succeeded backup, or a storage delete was called |
| `exact_backup_restored` | the restored world is not the backed-up world |

Scenarios also fail on `one_operation_per_wake` (a replay or concurrent join
got a second operation), `no_start_from_bad_evidence` (a refused wake
created, restored or started anything) and `expected_outcome`.

A safe refusal is a passing fault scenario, not a successful player start.
The report counts the two separately.

### Pending, not counted

These are listed in every report and never counted as passes:

- `idle_shutdown_and_retirement`: automatic idle shutdown is not on main.
- `pre_delete_restore_check`: the retirement boot test is planned, not
  implemented.
- `proxmox_hosting`: there is no Proxmox hosting adapter on main.
- `lobby_transfer_after_readiness`: Velocity transfer is proved by the
  Velocity tests, not driven by this harness.
- `controller_kill_during_wake`: trials stop the controller gracefully. A
  process kill is proved for plain provision only.

## Running it

The trials need the reference adapters' Unix executables and local streams.
On Windows every trial skips, the report says so, and the test is reported
as skipped. Run it on Linux (CI or a Linux host).

The smoke suite, one trial of each scenario, runs in the normal `go test
./...` with no settings. CI also runs it on its own, prints the report and
fails if a trial skipped:

```sh
go test ./internal/controllerruntime -run '^TestLifecycleReliability$' -count=1 -v
```

A long run sets the trial count and writes a JSON report:

```sh
GSC_RELIABILITY_TRIALS=1000 GSC_RELIABILITY_PARALLEL=8 \
GSC_RELIABILITY_REPORT=reliability-1000.json \
GSC_RELIABILITY_REVISION=$(git rev-parse --short HEAD) \
go test ./internal/controllerruntime -run '^TestLifecycleReliability$' -count=1 -timeout 3h
```

| Setting | Default | Bounds |
|---|---|---|
| `GSC_RELIABILITY_TRIALS` | unset: smoke suite | 1 to 1,000,000 |
| `GSC_RELIABILITY_SEED` | 1 | any unsigned 64-bit integer |
| `GSC_RELIABILITY_FIRST` | 0 | 0 to 1,000,000,000 |
| `GSC_RELIABILITY_PARALLEL` | 2 | 1 to 16 trials at once |
| `GSC_RELIABILITY_MAX_DURATION` | 8m | 1s to 24h; trials not started by then are reported as not attempted |
| `GSC_RELIABILITY_SCENARIO` | all, round robin | one scenario name |
| `GSC_RELIABILITY_REPORT` | none | path of the JSON report |
| `GSC_RELIABILITY_REVISION` | none | build label written to the report |

Set `-timeout` above the maximum duration. Each trial uses its own temporary
directory, removed when it ends.

To reach 30,000 cycles over time, run batches with the same seed and
consecutive `GSC_RELIABILITY_FIRST` values, keep every report, and add up
their `attempted` and outcome counts. Never rerun only the failed trials to
replace their results: a rerun is a new run with its own report.

## Seeds and reproducing a failure

Trial `i` of seed `s` always runs the same scenario with the same random
choices, whatever the batch size, parallelism or other trials. Its random
source is seeded from `s` and `i` alone, and scenarios are picked round
robin by `i`. Timing between the controller's goroutines is not seeded, so a
race-dependent failure may need several runs of the same trial.

Each failed trial is listed in the report with its violations and the
command that runs it alone, for example:

```sh
GSC_RELIABILITY_SEED=1 GSC_RELIABILITY_FIRST=37 GSC_RELIABILITY_TRIALS=1 GSC_RELIABILITY_SCENARIO=wake_interrupted_by_restart go test ./internal/controllerruntime -run '^TestLifecycleReliability$' -count=1 -v
```

## Clock

The wake path has no injectable clock: the runner and provision workflow use
the wall clock. Trials therefore run in real time, and wake durations are the
scripted adapters' wall time plus any injected delay. They show relative
cost, not provider latency. The harness does not shorten timeouts or weaken
guards to go faster.

## Report

The JSON report (`gsc-lifecycle-reliability/v1`) holds the revision, Go
version, platform, seed, first trial, planned, attempted and not attempted
counts, elapsed time and run trials per minute, then per scenario and in
total: success, safe refusal, failed, skipped, timed out, retries and wake
duration p50, p95 and max (nearest rank). It counts every attempted trial,
lists violations by invariant, and lists up to 100 failures with their
reproduction commands; `failures_total` counts them all. It contains no
credentials, hostnames or world data.

## Measured cost

Measured on 2026-12-17 at base `eab6e4b35b` with this change uncommitted, on
one 8-core Windows 11 desktop (Go 1.27.4). The reference adapters cannot run
as child processes on Windows, so these runs used a local, uncommitted test
overlay that serves the same scripted adapters in-process over the same
adapter protocol. Linux figures, with real child processes, follow below.

| Run | Workers | Attempted | Success | Safe refusal | Failed | Elapsed | Trials/min | Peak memory | Peak temp files |
|---|---|---|---|---|---|---|---|---|---|
| smoke | 2 | 11 | 7 | 4 | 0 | 4.8 s | 137 | not measured | not measured |
| 100 | 4 | 100 | 64 | 36 | 0 | 33.7 s | 178 | 225 MB | 1.3 MB |
| 1,000 | 8 | 1,000 | 636 | 364 | 0 | 175.3 s | 342 | 466 MB | 2.7 MB |

At that rate, 30,000 trials would take about 90 minutes with 8 workers on
that machine. Temporary files are removed as each trial ends; none were left
after any run.

On Linux the adapters run as real child processes. The smoke run in Go
validation run 50211442047, at commit `8b5731cf42`, gave:

| Runner | Workers | Attempted | Success | Safe refusal | Failed | Elapsed | Trials/min |
|---|---|---|---|---|---|---|---|
| GitHub-hosted amd64 | 2 | 11 | 7 | 4 | 0 | 6.4 s | 103 |
| GitHub-hosted ARM64 | 2 | 11 | 7 | 4 | 0 | 5.8 s | 113 |

At those rates, 30,000 trials would take about 4.4 to 4.9 hours with 2
workers. That is a rough projection from 11 trials. Memory, temporary files
and the gain from more workers have not been measured on Linux, so run 100 and
1,000 trials there before a 30,000-trial run.

Sample summary from the 1,000-trial run (seed 1, trials 0-999):

```text
scenario                            attempted success safe_refusal failed retries wake_ms p50 / p95 / max
returning_player_after_restart             90      90            0      0     180   339 /  468 / 1395
wake                                       91      91            0      0       0   328 /  485 / 1195
wake_backup_read_fails_then_rejoin         91      91            0      0      91   449 /  610 / 1295
wake_concurrent_joins                      91      91            0      0       0   330 /  506 / 1066
wake_from_spoiled_backup                   91       0           91      0       0    67 /  134 /  204
wake_from_unknown_backup                   91       0           91      0       0     - /    - /    -
wake_interrupted_by_restart                91      91            0      0     182   427 /  575 / 1129
wake_readiness_unproven                    91       0           91      0       0   326 /  487 / 1596
wake_repeated_requests                     91      91            0      0     225   326 /  392 / 1341
wake_restore_reply_lost                    91       0           91      0       0   255 /  376 /  925
wake_slow_dependencies                     91      91            0      0       0  1367 / 2067 / 2584
TOTAL                                    1000     636          364      0     678   346 / 1395 / 2584
invariant violations: none; timed out: 0; not attempted: 0
```

`wake_restore_reply_lost` ended in a safe hold in every trial: after a lost
restore reply the wake stops for an operator instead of recovering. This is
the intended behavior, also pinned by
`TestReferenceControllerLeavesALostRestoreReplyToAnOperator`: the controller
never learned the restore's reference, so it cannot inspect it. It is not a
successful player start.

Before relying on these checks, they were tested against deliberate defects
that were then reverted. When readiness accepted an `unknown` result, all 3
`wake_readiness_unproven` trials failed `expected_outcome`. When a lost create
reply was retried instead of reconciled, the affected
`wake_interrupted_by_restart` trial failed.
