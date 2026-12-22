# proxmoxhosting

A hosting adapter for one enrolled Proxmox VE guest. It implements `hosting.instance.inspect`, `hosting.instance.start` and `hosting.instance.stop` through [`internal/proxmoxapi`](../proxmoxapi).

**Status: library only.** The runtime does not register it and no configuration selects it. It has been tested only against scripted HTTPS responses, never against a live Proxmox host.

- **Exact guest.** The configuration names one node, VMID and guest name. The instance ID must equal `node/vmid`, for example `pve01/101`; it is compared, never parsed. The guest's name is checked on every read, because a VMID can be reused.
- **Reads fail closed.** A guest that cannot be read is an error, never `stopped` or gone. A locked or paused guest is `unknown`, and gets no power request.
- **Stop is a graceful shutdown.** A guest that does not stop in time keeps running. There is no hard stop, reboot, create or destroy.
- **Tasks.** A power request returns a task ID (UPID). The adapter follows that task, then confirms the guest's state before it reports `completed`. A task still running after the configured wait is `accepted` with its UPID; a retry follows the same task.
- **Lost replies.** If the reply to a request is lost, the result is `outcome_unknown` and no second request is sent. The hold ends when the guest reaches the requested state, or when an inspection at least 10 minutes later still shows the old state.

The record of an unsettled request is in memory only. After a restart the controller's durable operation record, and the protocol's rule to inspect before retrying, prevent a duplicate.
