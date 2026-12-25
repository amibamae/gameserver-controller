# proxmoxhosting

A hosting adapter for one enrolled Proxmox VE guest. It implements `hosting.instance.inspect`, `hosting.instance.start` and `hosting.instance.stop` through [`internal/proxmoxapi`](../proxmoxapi).

**Status: library only.** The runtime does not register it and no configuration selects it. It has been tested only against scripted HTTPS responses, never against a live Proxmox host.

- **Exact guest.** The configuration names one node, VMID and guest name. The instance ID must equal `node/vmid`, for example `pve01/101`; it is compared, never parsed. The guest's name is checked on every read, because a VMID can be reused.
- **Reads fail closed.** A guest that cannot be read is an error, never `stopped` or gone. A locked or paused guest is `unknown`, and gets no power request.
- **Stop is a graceful shutdown.** A guest that does not stop in time keeps running. There is no hard stop, reboot, create or destroy.
- **No HA guests.** Proxmox's high-availability manager only queues a power change, so a guest it manages can be inspected but not started or stopped.
- **Tasks.** A power request returns a task ID (UPID), which must name this guest and the expected task type. The adapter follows that task and then reads the guest. `completed` means the guest was seen in the requested state. `accepted` means the task was seen running and the guest was seen in its old state. Anything else is `outcome_unknown`.

## One request at a time, across restarts

Before a request is sent, it is saved in the controller's state database with the operation and step, the exact target (endpoint, node/VMID, guest name, adapter and environment), the token's user, and the guest's tasks that already exist. The task ID is added when the reply arrives. Every call reads this record first, so a restarted controller continues where the last one stopped. Each request has a generation, and a change to an older one, or a request prepared before a newer one, is refused.

While a request is pending, no other start or stop is sent. Inspect, start and stop all check whether it is over. The guest's state alone never proves that: someone else may have changed it while the request is still on its way.

| Proxmox's answer about the task | The request is over |
| --- | --- |
| It is running, there is no answer, or the answer is unclear | **no, however long it takes** |
| It ended, or its known ID is no longer listed | at once if the guest was seen in the requested state, otherwise after a 10-minute hold |
| It is not listed and its ID was never known | after a 10-minute hold, whatever the guest's state |

A locked, paused or unreadable guest also keeps the request pending.

- **Lost reply.** Proxmox adds a task to its list before it answers, so the list shows whether the request arrived. The adapter adopts a task only if it is the one new task of the same token. Another new task of the same account is ambiguous, and the request stays pending.
- **Missing task.** This counts only if the list was read with the token that sent the request, because a token without `Sys.Audit` sees only its own tasks, and only while no task of the same type is running.
- **Hold.** It starts when this process first sees the task ended or missing, and is not saved. A restart starts it again, and so does a lost task that turns up, so a clock change or a long outage cannot shorten it.
- **Nothing to compare with.** If the task list cannot be read, the record cannot be saved, or a task of the same type is already running, nothing is sent.

## Known limits

- **A request can stay pending until an operator helps.** This happens if Proxmox never answers about the task, or if the token, endpoint, guest name, adapter ID or environment changed while the request was pending. Restoring the old value helps. Until then, a changed endpoint, name, adapter ID or environment refuses every call, inspect included. There is no command to clear the record.
- **An ambiguous lost reply stays pending.** If a reply was lost and the list then shows two or more new tasks of the same type from the same Proxmox account, or one from another token of that account, the adapter cannot tell which is its own. The request stays pending, even after those tasks end, until they leave the list (the newest 50 tasks of that type for this guest). Use a separate Proxmox account for this controller to make this unlikely.
- **`completed` can come before the request is over.** If the guest is seen in the requested state while the request's task is unresolved, the result is `completed`, but the record stays pending. The opposite action is refused until the request is over, which can take at least 10 minutes.
- **Same node name and VMID on two Proxmox installations.** The record is keyed by `node/vmid` alone, so renaming the endpoint cannot hide a pending request. While one installation's request is pending, an adapter for the same `node/vmid` on another one refuses all calls.
- **An older state database.** Restoring a snapshot loses requests made after it. The adapter then refuses to send while a task of the same type is still running, but it cannot see a request that has not become a task yet.
- **A guest that was replaced.** A new guest with the same VMID and name is not told apart from the old one.
- **The 10-minute hold is not proof.** A request could reach Proxmox later than that, and a guest can finish a graceful shutdown after its task and the hold have ended. Check the hold against the real guest before live use.
- **Calls take turns.** A start or stop can follow its task for up to the configured wait (at most 5 minutes), and an inspection waits behind it. Keep that wait shorter than the caller's step deadline: if the deadline ends first, the guest cannot be read and the result is `outcome_unknown`.
- **A repeated step can send again.** If an operation repeats a step after its request is over and the guest has left the requested state since, a new request is sent. The saved operation and step are not compared. Decide this when the adapter is connected to a workflow.
