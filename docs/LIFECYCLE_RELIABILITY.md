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
durable bbolt store and the workflow runner, with the existing scripted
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
| `wake_interrupted_by_restart` | Holds one of create, instance wait, bootstrap inspect, restore inspect, unit inspect or readiness check, the next one in each round of scenarios (the smoke suite holds the create); stops the controller, releases the call, restarts and replays the wake | success |
| `wake_slow_dependencies` | Delays the backup read and some of create, wait, restore, unit start and readiness by 50-499 ms each | success |
| `wake_backup_read_fails_then_rejoin` | The backup read loses its reply; that wake fails with no VM, then a new join wakes | success |
| `wake_from_spoiled_backup` | The stored backup is corrupt, missing or from another version | safe refusal, no VM, no restore |
| `wake_from_unknown_backup` | Names a backup that does not exist | safe refusal before acceptance |
| `wake_create_reply_lost` | The VM create takes effect but its reply is lost; every second round of scenarios also stops the controller while the reply is outstanding, restarts it and resends the wake (the smoke suite does not restart) | success, with exactly one create and one lookup of the VM by its resource key |
| `wake_restore_reply_lost` | The restore takes effect but its reply is lost | success or safe refusal |
| `wake_after_destroy_reply_lost` | The approved VM destroy takes effect but its reply is lost, and a returning player joins before the controller knows; every second round of scenarios also stops the controller while the reply is outstanding, restarts it and resends the destroy (the smoke suite does not restart). The player then joins again | the first join gets `core.operation.conflict` and calls no adapter; one destroy, proved by one extra inspection of the VM; then success |
| `wake_readiness_unproven` | Readiness never passes | safe refusal; the server never becomes ready |
| `wake_during_dependency_outage` | Refuses the VM create, the restore or the unit start before it takes effect, as during a provider, game server or host outage, the next one in each round of scenarios (the smoke suite the create); ends the outage, then sends a new join | safe refusal held at the refused call; the new join gets `core.operation.conflict` |
| `wake_controller_killed` | Runs the wake in a separate controller process with every reply slowed by 40 ms, kills that process 0-49 ms after the adapters received one call (the smoke suite 0-9 ms), or as the wake is sent, then restarts and resends the wake. Each round of scenarios takes the next call (the smoke suite the create). The wake must keep its operation | success, or a safe refusal held at the killed call |
| `returning_player_after_restart` | Wakes, restarts the controller, replays the wake, stops, then starts again for a returning player | success |

Invariants checked after every trial that reached its wake, whatever its
outcome:

| Invariant | Fails when |
|---|---|
| `no_unauthorized_destroy` | any VM destroy happens after the approved one |
| `one_instance_per_wake` | there are more VM creates than wakes that reached their create step |
| `verified_restore_before_start` | a wake starts the game before `restore-backup` and `inspect-restore` succeeded, or inspected another backup |
| `readiness_before_ready` | the server is ready and the last operation that changed it, a wake or a later start, has no succeeded `check-readiness` step |
| `last_known_good_backup_kept` | the named backup is no longer a succeeded backup, or the stored object or its version changed |
| `exact_backup_restored` | the restored world is not the backed-up world |

Scenarios also fail on `one_operation_per_wake` (a replay or concurrent join
got a second operation), `no_start_from_bad_evidence` (a refused wake
created, restored or started anything, or a join refused during a destroy
called any adapter), `outage_reached` (an outage
trial's call was not refused as described below) and `expected_outcome`. A failed trial
whose state could not be read reports `invariants_not_checked`. A trial is
classified after its cleanup, so a controller that fails to close fails it.

A safe refusal is a passing fault scenario, not a successful player start.
The report counts the two separately.

`wake_controller_killed` may end in a safe refusal only when the kill landed
during a call that changes something and whose effect cannot be proved
afterwards. The controller records a call before it makes it, so a create that
never reached the provider looks the same as one whose reply was lost. The
trial fails unless that wake waits for an operator at exactly that call, with
the server lock held. It also fails on `no_repeated_write`: a call that changes
something was made twice. Only the unit start may be repeated, once, when the
kill landed during it, the wake succeeded and the order of its calls shows why:
an inspection between the two starts, and only the usual one after them.

The moment after the call is seeded, but where the kill lands also depends on
the machine. The report counts it under `kills_landed`, read from the store
before the restart: before acceptance, during a call, between calls or after
the end.

This scenario does not notice a controller that gives up on a lost create or
unit start that it could have proved: that wake is held too, which is safe.
`TestReferenceControllerRecoversAWakeKilledDuringAnyCall` covers that. It kills
the controller in each of the 13 calls after the call took effect, and requires
the exact recovery of each.

`wake_during_dependency_outage` refuses its call before the call takes effect.
A refused call that changes something looks to the controller like one whose
reply was lost, so the trial fails unless the wake waits for an operator at
exactly that call, with the server lock held, and still refuses a new join
after the outage ends. A refused call is recorded apart from the calls that
reached the scripted adapters, so it never counts as a VM create. The
controller reconciles each refused call, but continues only on proof: it
looks the VM up by its resource key and holds the wake when none is found;
it holds a restore that never began, which leaves nothing to inspect; and it
inspects the unit, finds it stopped and starts it once more, which the outage
refuses again. The trial therefore fails unless the call was refused exactly
once, or, for the unit start only, twice with one unit inspection between,
and the wake is held with `core.reconciliation.operator_required`, or with
`core.operation.retry_limit` after the unit start's one retry.
On main, a wake held this way stays held across a controller restart, so an
outage that refuses the create or the restore needs an operator. By the
code, one that ends before the unit start is repeated would not, but no
trial ends an outage that early.

In `wake_after_destroy_reply_lost`, two guards refuse the first join: the
server is not yet destroyed when the wake is planned, and the destroy still
holds the server lock when it is accepted. The trial fails only if neither
refuses, so it does not notice the loss of one of them. Its restart closes the
controller, which records the lost reply first; it is not a crash.
`TestReferenceControllerRecoversADestroyKilledAfterTheVMIsGone` covers a
controller killed at the same moment.

### Pending, not counted

These are listed in every report and never counted as passes:

- `idle_shutdown_and_retirement`: automatic idle shutdown is not on main.
- `pre_delete_restore_check`: the retirement boot test is planned, not
  implemented.
- `proxmox_hosting`: there is no Proxmox hosting adapter on main.
- `lobby_transfer_after_readiness`: Velocity transfer is proved by the
  Velocity tests, not driven by this harness.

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
GSC_RELIABILITY_MAX_DURATION=2h \
GSC_RELIABILITY_REPORT="$PWD/reliability-1000.json" \
GSC_RELIABILITY_REVISION=$(git rev-parse --short HEAD) \
go test ./internal/controllerruntime -run '^TestLifecycleReliability$' -count=1 -timeout 3h
```

| Setting | Default | Bounds |
|---|---|---|
| `GSC_RELIABILITY_TRIALS` | unset: smoke suite | 1 to 1,000,000 |
| `GSC_RELIABILITY_SEED` | 1 | any unsigned 64-bit integer |
| `GSC_RELIABILITY_FIRST` | 0 | 0 to 1,000,000,000 |
| `GSC_RELIABILITY_PARALLEL` | 2 | 1 to 16 trials at once |
| `GSC_RELIABILITY_MAX_DURATION` | 8m | 1s to 24h; no trial starts after it |
| `GSC_RELIABILITY_SCENARIO` | all, round robin | one scenario name |
| `GSC_RELIABILITY_REPORT` | none | absolute path of a new JSON report; an existing file is refused |
| `GSC_RELIABILITY_REVISION` | none | build label written to the report |

Set `-timeout` above the maximum duration. A long run also stops starting
trials two minutes before `-timeout`, so give even a one-trial reproduction
more than that (the default of 10m is enough). Trials that never started are reported
as not attempted, and the test then fails as an incomplete run. The report is
written whenever a trial starts or ends, so a killed run keeps every finished
trial and lists the ones it cut off under `unfinished_trials`, and under
`failing_trials` too if they had already failed. Each trial uses its own temporary directory, removed when
it ends.

Choose one scenario with `GSC_RELIABILITY_SCENARIO`, not with a subtest
filter in `-run`: the filtered trials count as not attempted. The interrupted
wake takes its next call every 15 trial indexes, so a run of only
`wake_interrupted_by_restart` needs at least 76 trials to cover all six, one
of only `wake_create_reply_lost` or `wake_after_destroy_reply_lost` at least
16 to cover the restart, one of only `wake_during_dependency_outage` at least
31 for its three refused calls, and one of only `wake_controller_killed` at
least 196 for its 14 kill moments.

Never rerun only the failed trials to replace their results: a rerun is a new
run with its own report.

### Long runs in batches

`reliability-batches` runs a large number of trials in batches and adds up
their reports. Run it from the repository root on an otherwise idle, dedicated
Linux test host with Go and git, not in CI. It needs a clean checkout, because
every report is labelled with the commit. Start small, check the rate and the
memory each batch reports, then raise `-trials` in a new directory:

```sh
go build -o /var/tmp/reliability-batches ./cmd/reliability-batches
/var/tmp/reliability-batches -trials 1000 -workers 4 -dir /var/tmp/gsc-reliability-1000
/var/tmp/reliability-batches -trials 30000 -workers 4 -dir /var/tmp/gsc-reliability-30000
```

| Flag | Default | Meaning |
|---|---|---|
| `-trials` | required | total trials, 1 to 1,000,000 |
| `-dir` | required | directory for the reports and logs, outside the repository |
| `-batch` | 1000 | trials in each batch |
| `-workers` | 2 | trials running at once, 1 to 16 |
| `-seed` | 1 | seed of the whole run |
| `-batch-duration` | 2h | longest time one batch may take |

After an interruption, run the same command again to resume. Finished batches
are kept, and the interrupted batch runs again from its start. The accounting
rules are:

- Each batch counts once, by its first finished attempt: every trial ran and
  the runner saw the process end. Every other attempt keeps its report, is
  listed as an extra attempt with its own counts and the trials it cut off,
  and still fails the run if one of its recorded trials failed.
- Only an interruption of the runner can be resumed. When a test process
  crashes, skips a trial or reaches its time limit, the run has failed for
  good: rerunning the command reports the same failure. Keep the directory and
  start again in a new one.
- Failed trials do not stop the run, and no rerun replaces them.
- A directory holds one run. `run.json` records its `-trials`, `-batch`,
  `-seed`, commit and the digest of the built test binary, and a resume with
  any other value is refused. Only one runner can use the directory at a time.
- A report whose counts do not add up is refused.

A runner that is killed outright (`SIGKILL`, a crash or a reboot) cannot
record how its batch ended. The batch runs again, and the earlier attempt is
listed as an extra attempt with the ending `unknown`. If its log shows a
crash, the run has failed for good. If a full disk kept both the ending and
the log from being written, a crash can look like a killed runner, so check
the free space and read the log of every `unknown` attempt. Its trial
process and scripted adapters may still run for a while; the directory stays in
use, and a resume is refused, until they end. Any interruption can leave `Test*` directories in the
temporary directory.

A trial that is running when the run is interrupted has no result. It is
listed as cut off and runs again with its batch. If it had already broken an
invariant or failed its scenario, it counts as a failed trial. A failure only
in its cleanup, such as a controller that does not close, is not counted: the
batch log names it. If the same trial is cut off more than once, run it alone
before trusting the result.

Start a run of many hours so that it survives a dropped SSH connection, for
example under `nohup` or in `tmux`. Otherwise the hangup interrupts it, and you
have to resume it.

The commit in the reports does not cover build settings such as
`GOFLAGS=-overlay`. The command prints a warning when `GOFLAGS` is set.

The memory figure is the largest drop in the host's available memory during
the batch, so anything else running on the host is included. Temporary file
use is not measured.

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
total: success, safe refusal, failed, skipped, timed out, retries and the
wake duration p50, p95 and max (nearest rank) of successful wakes. Refused,
failed and timed-out wakes have no duration there. It counts every attempted trial,
lists violations by invariant, and lists up to 100 failures with their
reproduction commands; `failures_total` counts them all. It contains no
credentials, hostnames or world data.

## Measured cost

Measured on 2026-12-18 at commit `d48b8be504`, on one 8-core Windows 11 desktop (Go 1.27.4). The reference adapters cannot run
as child processes on Windows, so these runs used a local, uncommitted test
overlay that serves the same scripted adapters in-process over the same
adapter protocol. Linux figures, with real child processes, follow below.

| Run | Workers | Attempted | Success | Safe refusal | Failed | Elapsed | Trials/min | Peak memory | Peak temp files |
|---|---|---|---|---|---|---|---|---|---|
| smoke | 2 | 11 | 7 | 4 | 0 | 5.8 s | 113 | 83 MB | 0.8 MB |
| 100 | 4 | 100 | 64 | 36 | 0 | 41.4 s | 145 | 263 MB | 1.3 MB |
| 1,000 | 8 | 1,000 | 636 | 364 | 0 | 231.9 s | 259 | 495 MB | 2.5 MB |

At that rate, 30,000 trials would take about 2 hours with 8 workers on that
machine. An earlier revision ran 1,000 trials there at 342 per minute, so the
rate varies between runs. Temporary files are removed as each trial ends; none were left
after any run.

On Linux the adapters run as real child processes. The smoke run in Go
validation run 50211442047, at the earlier commit `8b5731cf42`, gave:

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
scenario                           attempted success safe_refusal failed retries  wake_ms p50 / p95 / max
returning_player_after_restart            90      90            0      0     180   490 /  842 / 1225
wake                                      91      91            0      0       0   447 /  770 / 1023
wake_backup_read_fails_then_rejoin        91      91            0      0      91   558 /  844 / 1292
wake_concurrent_joins                     91      91            0      0       0   426 /  776 / 1165
wake_from_spoiled_backup                  91       0           91      0       0     - /    - /    -
wake_from_unknown_backup                  91       0           91      0       0     - /    - /    -
wake_interrupted_by_restart               91      91            0      0     182   575 / 1007 / 1367
wake_readiness_unproven                   91       0           91      0       0     - /    - /    -
wake_repeated_requests                    91      91            0      0     225   445 /  825 / 1160
wake_restore_reply_lost                   91       0           91      0       0     - /    - /    -
wake_slow_dependencies                    91      91            0      0       0  1534 / 2421 / 2871
TOTAL                                   1000     636          364      0     678   530 / 1691 / 2871
invariant violations: none; timed out: 0; not attempted: 0
```

`wake_restore_reply_lost` ended in a safe hold in every trial: after a lost
restore reply the wake stops for an operator instead of recovering. This is
the intended behavior, also pinned by
`TestReferenceControllerLeavesALostRestoreReplyToAnOperator`: the controller
never learned the restore's reference, so it cannot inspect it. It is not a
successful player start.

These checks were tested against deliberate defects, each then reverted. The
smoke suite caught all six:

| Defect | Caught as |
|---|---|
| A lost create reply is retried instead of reconciled | `expected_outcome` |
| A lost restore reply is retried | `exact_backup_restored` |
| The provider gets two creates for one wake | `one_instance_per_wake` |
| The same, and the scenario stops early | `one_instance_per_wake` |
| The stored backup disappears during a wake | `last_known_good_backup_kept` |
| The controller fails to close after the trial | failed trial |

Earlier, when readiness accepted an `unknown` result, all 3
`wake_readiness_unproven` trials failed `expected_outcome`.
