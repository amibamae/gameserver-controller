# Minecraft wake and transfer UX

**Status:** Planned reference behavior for Velocity and the GSC controller.
This is not a new Protocol 1.0.0 operation, a claim of live support, or
permission to turn on automatic teardown.

## How players choose a world

- **Join by hostname.** Map an allowlisted hostname such as
  `survival.example.com` to a configured world. If the assigned backend is
  already verified ready, send the player there. Otherwise keep them in the
  always-on lobby while the world wakes. A lobby-only hostname such as
  `lobby.example.com` does not wake anything. Both names can point to the
  same Velocity proxy. No lobby button is required.
- **Switch with `/gsc server <name>`.** Players can request a ready or offline
  world from the lobby or another backend. A world can be command-only:
  it won't wake from a hostname join, but an authorized `/gsc server survival`
  can wake it. On a proxy with the optional `/server` integration enabled,
  `/server survival` does the same thing for that configured world. Keep
  players where they are while they wait if that connection can remain
  there. `/gsc server lobby` returns them to the
  lobby without waking a backend.
- **Cancel with `/gsc cancel`.** It clears only the caller's pending
  transfer. Choosing a different destination replaces the old intent;
  disconnecting removes it. A reconnect needs a fresh request.

Both entry points use the same configured world IDs, access rules, and
wake coordination. Check access after login and before requesting compute.
Hostnames select destinations; they do not grant permission. Server-list
pings, unauthenticated connections, and unknown hostnames never wake a VM.
A request for a world already waking joins that wake instead of starting
a second one.

## Command compatibility

[Velocity already owns `/server`](https://docs.papermc.io/velocity/built-in-commands/).
Leave it alone by default and use the GSC commands above. Do not register a
global `/cancel`. If the proxy's existing command setup supports it, an
operator may opt in to `/server <name>` for the configured GSC worlds and
`/server cancel` as a shortcut. Preserve native listing and unrelated
destinations, existing permissions, and other plugins' command ownership.
Do not silently replace an existing command or alias. If the alias would
shadow a target or conflict with a plugin, leave it disabled and use
`/gsc cancel`.

On an opted-in proxy, intercept an authorized player's `/server <name>`
for a configured GSC world before Velocity tries to look up a registered
backend. This must work for a cold world that has no registration yet.
If the backend is not verified ready, consume the command and start or
join its wake instead of showing the stock unavailable message. Show the
GSC progress to the requesting client. Leave bare `/server`, unmanaged
destinations, and commands denied or handled by another plugin alone.
A missing or stale registration never grants permission to route early.

## What players see

Send short, private chat messages to each waiting player when the phase
changes. Do not broadcast to the whole server or repeat on every poll.
Use actual progress. Show a phase only when the controller can confirm
it and skip phases that don't apply to the setup:

- **Starting the server…** Provisioning or starting the backend.
- **Setting up secure access…** Preparing an authenticated connection to
  the new VM. Keep exact SSH or tunnel setup details in operator diagnostics;
  never include keys or raw diagnostics in player chat.
- **Downloading your world backup…** Add **from Wasabi** when that is the
  configured source. Only show a percentage if both the transferred bytes
  and total bytes are known.
- **Restoring and verifying your world…** A completed download by itself
  is not proof that the world is ready.
- **Starting Minecraft…** Paper is loading the world. If Paper is ready
  but Velocity still needs to verify the route, use **Checking the connection…**

When recent successful wakes for the same deployment profile provide enough data,
use their local average wake time as the expected baseline. Estimate the
remaining time using the elapsed wake time and, when available, timings
for the current phase. Show a rounded range, such as **Restoring Survival ·
about 1–2 minutes**, rather than a promise. Do not include already-running
joins, failed wakes, or cancelled wakes in that timing sample. With too
few comparable samples or stale timings, show the phase without an ETA.

Once the wake exceeds its usual time, send one private **Taking longer
than usual** update and stop showing the old ETA. If the controller can
identify the outstanding step, include it: **Taking longer than usual ·
waiting for Vultr to respond** or **Taking longer than usual · waiting for
the new VM to respond**, or **Taking longer than usual · setting up secure
access**. If the cause is unclear, report only the current
verified phase or the generic delay. Send another update only if the
phase or outcome changes; do not expose raw provider errors or logs.
Use these extra messages only when there is a real wait, rather than
adding a chat line to every wake:

- **Waiting for a server slot…** The wake is actually queued behind a
  capacity limit and hasn't requested a VM. If admission was rejected
  and there's no queue, say it could not start instead of claiming it is queued.
- **Preparing Minecraft and plugins…** The VM is up and bootstrap is still
  installing or verifying the pinned software. Use **Minecraft is still
  loading the world…** once Paper has started but isn't ready, and
  **Checking the connection…** if Paper is ready and the proxy check is pending.
- **Checking whether the server was created…** A dispatched create has an
  uncertain outcome. GSC is reconciling the original request without
  sending another create. If it needs operator intervention, remove the
  ETA and say **This world needs an operator’s help. You can keep playing
  here.** This isn't an instruction to retry or to clean up a VM.

Report the failure plainly if the restore or readiness check
fails and leave the player in the lobby or on their current backend.
Do not send them into an empty replacement world.

Transfer only after the intended backup has been verified and restored,
Paper has reported fresh readiness, and Velocity has registered and
successfully pinged that exact backend. Immediately before transfer, check
that the same live connection is still waiting for this world and that the
same backend is still freshly verified. When the move is about to be
dispatched, send a private **Moving to Survival…** message and transfer
without an artificial delay or countdown. If the player cancels, changes
destinations, disconnects, or the backend loses readiness before dispatch,
do not move them on the stale request.

Player identity stays in Velocity; GSC does not need usernames, UUIDs,
or player IPs to wake a world. Discard routing intent at disconnect and
keep player identifiers out of reliability reports.

## When the last player cancels

| State after a player drops their request | Expected behavior |
| --- | --- |
| Another player is still waiting after this cancellation | The shared wake continues. Waiters from hostname joins and commands count equally. |
| No waiters, and GSC can confirm it has not dispatched a VM create | Cancel the pending wake so no VM is created. Serialize the decision with new demand and create dispatch so a late cancellation cannot undo a new player's request. |
| Create dispatched, but the outcome is unknown | Reconcile that exact request. Do not issue a second create or infer that no VM exists. If absence is confirmed and nobody is waiting, do not retry. |
| VM already created or discovered during reconciliation | Do not transfer the cancelled player. The VM follows normal idle-shutdown policy once enabled, with its own verified-backup and retirement safeguards. The player command never stops or deletes it directly. |

For the Vultr reference path, each cold wake creates at most one fresh
VM; there is no paid standby backend. Velocity owns the player intent.
GSC owns provisioning, verification, and any later retirement. Apply the
no-dispatch rule at the controller boundary; cancelling a transfer in
Velocity does not cancel a provision already accepted by the controller.
Keep the pre-dispatch cancellation case unverified until a test proves
that reaching zero waiters prevents the provider call.

## What to prove offline first

Use the normal controller and Velocity with scripted hosting/storage, then
follow the [Minecraft rehearsal guide](MINECRAFT_REHEARSAL.md) for an
isolated Paper restore and an explicitly approved provider test.

- A hostname join and a GSC switch command for the same world share one
  wake. Ready backends transfer immediately; pings, lobby-only joins,
  and unauthorized or unknown destinations do not provision.
- Native `/server` still works with GSC aliases off. When opted in, aliases
  route only the configured targets and refuse conflicting registrations.
  Use a real Velocity client to request an unregistered cold world: it
  receives GSC progress in place of the native unavailable response, a
  rough ETA only with suitable timing data, and one wake shared with a
  simultaneous hostname join. Check that progress is private and that
  **Moving to Survival…** immediately precedes the ready transfer, with
  no countdown. With recorded timings and a controllable clock, verify
  that passing the local baseline replaces the ETA with a single delay
  message. Distinguish a pending provider reply from a known VM that
  hasn't responded, and make no attribution when the evidence is unclear.
  Verify secure-access, download, restore, and Minecraft readiness messages
  follow the observed phase and never contain keys or raw diagnostics.
  Distinguish queued capacity from refused admission, software preparation
  from a Paper readiness wait, and reconciliation from a wait that requires
  an operator. Operator intervention clears the ETA.
  Cancelling or losing readiness before dispatch prevents that transfer.
- One player can cancel without affecting other waiters. The last waiter
  cancelling before dispatch yields zero create calls. A new request
  racing that cancellation either keeps the current wake or starts a new
  one after the old intent is cleared, never two creates.
- Cancellation after dispatch, a lost create reply, and controller restart
  do not create a duplicate or authorize cleanup. An already-created
  empty VM follows the normal idle policy, not the cancel command.
- A wrong or corrupt backup, stale readiness, or a failed Velocity ping
  never sends a player to the backend. Disconnect, reconnect, and a new
  destination choice prevent a stale transfer.
