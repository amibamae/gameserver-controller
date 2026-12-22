# Recovering a held provision

A `server.provision`, including a wake with `restore_backup_id`, stops in
`needs_operator` when the controller cannot prove what an interrupted call did.
The server lock and the capacity reservation stay in place. This page lists
each kind of hold, the evidence that ends it safely, and what
`controller-setup recovery` supports today.

Everything here is tested with scripted adapters only. No live provider has
been used.

## Rules

- A person records a decision. The controller then repeats its own read-only
  check of the original operation. The decision never replaces that check.
- The controller never sends a held VM create, bootstrap delivery, install,
  restore or unit create again.
- A held unit start is the one writing call it may send again, and only after
  `execution.unit.inspect` reports that exact unit `stopped` or `absent`. The
  controller already does this without an operator, and `retry_limit` bounds it.
- Missing, unknown or conflicting evidence keeps the operation, the server
  lock and the capacity reservation exactly as they were.
- Protocol 1.0.0 already allows `needs_operator` to `reconciling` when an
  authorized operator directs it ([operations.md](../protocol/operations.md),
  section 15). Recovery is local, so there is no new public API operation.

## Holds and their safe exits

"Dispatched" means the controller recorded the call before the interruption,
so the call may or may not have reached the adapter.

| Held at | What can prove the result | Safe exit | Supported |
|---|---|---|---|
| `create-instance`, dispatched, VM exists | One exact match in a complete provider inventory, by the operation's own resource key | Look the VM up again. One match completes the step; the wake continues on that VM | Yes |
| `create-instance`, dispatched, no VM | Nothing the controller can read. The protocol says zero matches do not prove that the request never took effect | Abandon the operation; see below. A lookup that still finds no VM keeps the hold | No |
| `deliver-bootstrap`, dispatched | `hosting.bootstrap.inspect` of the exact execution, which needs an execution ID the controller never received | The operator names the execution ID. The inspection must return the same VM, execution, revision and digest | Yes |
| `restore-backup`, dispatched | `game.restore.inspect` of the exact execution, which also needs its ID | The operator names the execution ID. The inspection must return the same backup, target and data generation, and every required check must pass | Yes |
| `install-game`, dispatched | `game.validate_installation` can verify every pinned artifact, but a provision neither plans it nor requires the adapter to offer it | Plan that read, then complete the step only on a `valid` result for the exact target, release and artifacts | No |
| `create-unit`, dispatched | `execution.unit.inspect` reports the state but not the checksum of the unit definition | None from reads alone. The contract lets an adapter answer a repeat of the same definition with `unchanged`, but that is a second writing call and needs its own decision | No |
| `start-unit`, dispatched | `execution.unit.inspect` of the exact unit | Inspect again. `running` completes the step. `stopped` or `absent` sends the start again, within `retry_limit`. Anything else waits or holds | Yes |
| A step that only reads, or a step that was never dispatched | The step itself, or the precondition that refused it | Correct the cause (adapter, configuration, `retry_limit`), then check again. A step that was never dispatched is then sent for the first time | Yes |

"Supported" for a bootstrap delivery or a restore means that the call reached
the adapter and left an execution to name. If it never arrived, there is no
execution ID, so the operation stays held; see [Holds with no exit
yet](#holds-with-no-exit-yet).

Where a hold is not supported, the command refuses and changes nothing. The one
exception is a create with no VM: the controller cannot know that before it
looks, so the command accepts the decision and the lookup keeps the hold.

## Evidence needed to abandon a create with no VM

No read and no repeated call can settle this hold, so it can end only by giving
the operation up. The evidence for that is written down here and is **not
implemented**.

Ending it releases the lock and the capacity slot. If a VM appeared later,
nothing would count it or delete it. The evidence must therefore show that no
VM exists and that none can still appear:

1. The create step was dispatched once, has no output and has no provider
   operation reference. The reservation is still `create_outcome_unknown`.
2. The controller process that sent the request has stopped, and the step's
   timeout has passed since the step started.
3. Two complete inventories, read by the controller through the hosting adapter
   after point 2 and separated by a documented settling time for that provider,
   both contain no match for the exact resource key.
4. The operator records where the provider itself shows no accepted create for
   that key, such as its account activity log or a support answer.

The controller would then, in one transaction, record the decision, fail the
step and the operation, move the server to `failed`, mark the reservation
`absent` and release the lock. Any match, incomplete inventory or lookup error
keeps the hold.

The protocol already allows those transitions, so this needs no protocol
change. It still needs an owner decision, for two reasons. A `failed` server
with no VM cannot be provisioned again today (`provisionStartRefusal`), so
abandoning would exchange a held server for a stranded one unless that rule
changes too. The settling time also has to come from provider evidence, which
scripted adapters cannot supply.

## Holds with no exit yet

These holds have a VM, and nothing the controller may do today ends them:

- a bootstrap delivery or a restore that never reached its adapter, or whose
  execution nobody can identify;
- a lost `install-game`;
- a lost `create-unit`.

Two kinds of exit are possible. Neither is implemented, and each needs an owner
decision:

- **Finish the operation.** The install needs the extra read in the table. For
  a bootstrap delivery, the hosting contract requires a repeat with the same
  instance, revision, digest and step to be idempotent or to return the
  existing execution. A repeat is still a second writing call, so the adapter's
  own proof of that behaviour is needed first.
- **Abandon the operation.** The lost call could still act on the VM, so the
  evidence must show that the VM is gone: the step's timeout has passed, and
  `hosting.instance.inspect` of the exact recorded instance reports
  `destroyed`. A failed lookup or `unknown` is not evidence. The controller
  would then fail the operation, release the capacity slot and release the
  lock. As above, the `failed` server could not be provisioned again without
  another rule change. A wake's backup is not changed.

## How a decision works

1. Stop the controller. It holds the database lock while it runs.
2. Run `controller-setup recovery show` to see the held step, the reason, the
   resource key and any earlier decisions.
3. Run `controller-setup recovery resume` with the held step, who decided, and
   the evidence ([example](CONTROLLER_SETUP.md#held-provisions)). The command checks the decision and stores it in the state
   database. It does not change the operation.
4. Start the controller. It matches the decision to the exact hold, moves the
   operation to `reconciling` through `Engine.Resume`, and logs
   `operator resume applied`, or `operator resume refused` with the reason.

A decision is bound to one hold: the operation, the held step, its attempt and
the time of the operation's last update. Every update changes that time, so a
decision works once. If the check still cannot prove the result, the operation
is held again with a new time, and a new decision is needed. Earlier decisions
are kept. Recording the same decision again for the same hold returns the
stored one; a different decision for the same hold is refused.

A crash before the operation moves leaves the decision unused, and the next
start applies it. A crash after that leaves the operation `reconciling`, and
the next start repeats the read-only check with the same decision.

## Limits

- An operation whose deadline has passed is refused, because resuming it would
  fail it and release the lock while its VM still exists.
- A wake keeps its backup bytes only for
  `controller.backup_staging.artifact_lifetime`. If they expire before the
  restore is dispatched, a resumed wake fails with
  `core.restore.readback_unusable`. The server is then `failed`, and its VM and
  capacity stay.
- Resuming can also end in a proven failure, such as a bootstrap the provider
  reports as failed. That fails the operation and releases the server lock. The
  VM and its capacity stay.
- A hold with no remaining step, such as `core.workflow.result_invalid`, is
  refused.
- Naming an execution is a claim, and a confirmed failure of that execution
  ends the operation, so name only the one this operation started. For a
  bootstrap the check is weaker than for a restore: the inspection result
  names the VM, execution, revision and digest, but not the operation. If the
  same bootstrap was also run on that VM by other means, the wrong ID can be
  accepted. If that run failed, the operation fails and the server lock is
  released although the real delivery is unresolved.
- The command trusts the local administrator's statement of who the operator
  is. It records that name with the user ID that ran the command.
