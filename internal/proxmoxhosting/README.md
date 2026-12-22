# proxmoxhosting

A hosting adapter for one enrolled Proxmox VE guest. It implements `hosting.instance.inspect`, `hosting.instance.start` and `hosting.instance.stop` through [`internal/proxmoxapi`](../proxmoxapi).

**Status: library only.** The runtime does not register it and no configuration selects it. It has been tested only against scripted HTTPS responses, never against a live Proxmox host.

- **Exact guest.** The configuration names one node, VMID and guest name. The instance ID must equal `node/vmid`, for example `pve01/101`; it is compared, never parsed. The guest's name is checked on every read, because a VMID can be reused.
- **Reads fail closed.** A guest that cannot be read is an error, never `stopped` or gone. A locked or paused guest is `unknown`, and gets no power request.
- **Stop is a graceful shutdown.** A guest that does not stop in time keeps running. There is no hard stop, reboot, create or destroy.
- **No HA guests.** Proxmox's high-availability manager only queues a power change, so a guest it manages can be inspected but not started or stopped.
- **Tasks.** A power request returns a task ID (UPID), which must name this guest and the expected task type. The adapter follows that task and then reads the guest. `completed` means the guest was seen in the requested state. `accepted` means the task was seen running and the guest was seen in its old state. Anything else is `outcome_unknown`.
- **One request at a time.** Until a request settles, no other start or stop is sent. It settles when the guest is seen in the requested state, or is still in its old state 10 minutes after the request was sent or its task was last seen running. Inspect, start and stop all check for this. A finished task alone does not settle a request, because its effect can follow later. Meanwhile inspect reports the pending request and its task ID.

## Known limits

- **A restart forgets a pending request.** The record is in memory only. If a reply was lost and the controller restarts, inspect reports a plain `stopped` while the start may still be running, and another start sends a second request. The caller must hold its retry after a restart; this adapter does not protect it.
- **The 10-minute hold is not proof.** Proxmox gives an ordinary guest about 30 seconds to start, but a guest with very large memory or PCI passthrough can take longer than the hold. Check the hold against the real guest before live use.
- **Calls take turns.** A start or stop can follow its task for up to the configured wait (at most 5 minutes), and an inspection waits behind it.
