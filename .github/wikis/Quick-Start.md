# Quick Start

Use this guide to run the controller locally and follow one request through the code. You don’t need AI, a provider account, or a game server.

## Run one local smoke test

Install Git and [the Go version required by `go.mod`](https://github.com/amibamae/gameserver-controller/blob/main/go.mod) (currently Go 1.26.0 or newer). Run this on Linux; on Windows, use WSL for the full HTTPS path. The native Windows test checks the TLS key permission rejection instead.

```sh
git clone https://github.com/amibamae/gameserver-controller.git
cd gameserver-controller
go test -count=1 -v ./cmd/controller -run '^TestServeDefinesServerWithSystemdCredential$'
```

Expect the named test to report `PASS`. It starts a loopback HTTPS listener with a temporary certificate, test-only credentials and a temporary bbolt database. It submits `server.define`, expects HTTP 202 and an operation URL, then polls until the operation succeeds. You don’t supply keys, configure systemd, or connect to Vultr, Proxmox, Wasabi, or Minecraft. The first run may download Go modules.

The example configuration deliberately disables the management listener. Use the test for this walkthrough, rather than starting `controller serve` with the example file. For host setup and a real listener, see [Controller setup](https://github.com/amibamae/gameserver-controller/blob/main/docs/CONTROLLER_SETUP.md) and [Configuration](https://github.com/amibamae/gameserver-controller/blob/main/docs/CONFIGURATION.md).

## Follow the request from startup to recovery

1. **Startup:** [`cmd/controller/main.go`](https://github.com/amibamae/gameserver-controller/blob/main/cmd/controller/main.go) loads the configuration, builds the runtime, starts the worker and serves HTTPS. [`runtime_build.go`](https://github.com/amibamae/gameserver-controller/blob/main/internal/controllerruntime/runtime_build.go) opens bbolt, registers adapters and runnable operations, and scans for interrupted work during startup.
2. **Admission:** [`managementapi/servers.go`](https://github.com/amibamae/gameserver-controller/blob/main/internal/managementapi/servers.go) handles the request. [`controllerruntime/api.go`](https://github.com/amibamae/gameserver-controller/blob/main/internal/controllerruntime/api.go) passes it to the admission service for validation, authorization and planning. [`store/operation_accept.go`](https://github.com/amibamae/gameserver-controller/blob/main/internal/store/operation_accept.go) durably records accepted work before it is queued.
3. **Execution:** [`controllerruntime/runner.go`](https://github.com/amibamae/gameserver-controller/blob/main/internal/controllerruntime/runner.go) drives the workflow engine and rediscovers eligible work if a queue notification is missed. `server.define` completes locally. For workflows with adapter steps, [`engine_dispatch.go`](https://github.com/amibamae/gameserver-controller/blob/main/internal/workflow/engine_dispatch.go) is the path from a persisted step to an adapter call.
4. **Recovery:** [`engine_recovery.go`](https://github.com/amibamae/gameserver-controller/blob/main/internal/workflow/engine_recovery.go) marks interrupted adapter steps as having an unknown outcome. [`engine_reconcile.go`](https://github.com/amibamae/gameserver-controller/blob/main/internal/workflow/engine_reconcile.go) evaluates the workflow’s evidence before any retry. The local smoke test doesn’t exercise provider recovery; see [the crash and recovery tests](https://github.com/amibamae/gameserver-controller/blob/main/internal/workflow/fault_crash_test.go) for that engine behavior with scripted adapters.

## What you can exercise today

| Status | Scope |
| --- | --- |
| **Runs today** | The normal controller serves authenticated management endpoints and runs `server.define`. Defining a server records metadata; it creates no VM and starts no game. |
| **Tested in isolation** | Provision, start, stop, backup, restore and destroy have workflow definitions and tests with scripted adapters. You can study their plans and failure behavior in [`internal/workflow`](https://github.com/amibamae/gameserver-controller/blob/main/internal/workflow); they do not yet run end to end through the normal controller. |
| **Planned** | One running controller that executes the full lifecycle, plus a supervised Proxmox and Wasabi rehearsal with a disposable Paper world. See [Protocol stabilization](https://github.com/amibamae/gameserver-controller/blob/main/docs/PROTOCOL_STABILIZATION.md) and [Minecraft staging](https://github.com/amibamae/gameserver-controller/blob/main/docs/MINECRAFT_STAGING.md). |

To run the broader checks or submit a patch, see [Contributing](https://github.com/amibamae/gameserver-controller/blob/main/CONTRIBUTING.md).
