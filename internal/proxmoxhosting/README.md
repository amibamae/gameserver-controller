# Proxmox Hosting Adapter (First PR: Inspect/Start/Stop)

## Overview

This adapter implements the first focused scope of the Game Server Controller's hosting adapter for Proxmox VE: **inspect**, **start** (existing VMs only), and **stop** with explicit retain decision per GSC policy.

## First PR Scope

### Capabilities Included
- `hosting.vm.inspect` - Inspect exact VM by ID
- `hosting.vm.start` - Start existing VM (no creation)
- `hosting.vm.stop` - Graceful stop with explicit retain from GSC

### Not Included (Future PRs)
- VM creation (no implicit create)
- Name-based mutation (exact VMID only)
- Destroy capability
- Reboot capability
- Default retention policy inference (GSC owns retention decision)

## Protocol Version: 1.0.0

This implementation follows **protocol 1.0.0** with no protocol changes:
- Exact VM identity binding (no name-based lookup yet)
- Async task reconciliation via UPID tracking
- Explicit retain per GSC policy, never inferred by Proxmox
- No fallback to deletion without explicit authorization

## Usage

### With Fake Client (Offline Testing)

```go
import "github.com/amibamae/gameserver-controller/internal/proxmoxhosting"

// Create fake client
client := newFakeClient(t)
client.AddExistingVM(100) // Mark VM 100 as existing

p, err := proxmoxhosting.NewProxmoxHosting(client)
if err != nil {
    log.Fatal(err)
}

// Inspect
resp, err := p.Invoke(ctx, adapter.InvokeRequest{
    Params: adapter.Params{
        Capability: "hosting.vm.inspect",
        Input: []byte(`{"type":"vmid:100"}`),
    },
})

// Start existing VM only
resp, err = p.Invoke(ctx, adapter.InvokeRequest{
    Params: adapter.Params{
        Capability: "hosting.vm.start",
        Input: []byte(`{"type":"vmid:100"}`),
    },
})

// Stop with explicit retain decision
resp, err = p.Invoke(ctx, adapter.InvokeRequest{
    Params: adapter.Params{
        Capability: "hosting.vm.stop",
        Input: []byte(`{
            "type": "vmid:100", 
            "graceful": true, 
            "retain": true
        }`),
    },
})
```

### Tests

Run unit tests with scripted fakes (no real Proxmox access):

```bash
go test -count=1 ./internal/proxmoxhosting/...
```

## Architecture

- `client.go`: API client interface for dependency injection
- `adapter.go`: Core adapter with inspect/start/stop handlers
- `vmmetadata.go`: VM state structures
- `fake_proxmox_test.go`: Scripted fake Proxmox client for offline testing
- `_test.go` files: Comprehensive test coverage

## Testing

### Exact VM Identity Binding
- Only exact numeric VMIDs are supported (no name-based mutation in first PR)
- Each request bound to exact VM identity from input

### Asynchronous UPID Reconciliation
- State re-checked after each async operation
- Handles unknown outcomes gracefully

### Duplicate Request Handling
- Idempotent operations verified
- Failed stops still return `accepted` for reconciliation

## Security Model

Follows [SECURITY.md](../../../../SECURITY.md):
- Telemetry off by default
- No credentials in code/config during development (scripted fakes)
- GSC owns explicit retention decision, Proxmox never infers authorization
- Failed or uncertain backups block destruction

## Next Steps (Future PRs)

1. **PR 2: Reboot Capability** - Implement reboot operation
2. **PR 3: Destroy Capability** - Add backup verification before destroy
3. **Full Integration** - Run full test suite and prepare for merge

## See Also

- [protocol/conformance/requirements.md](../../../../protocol/conformance/requirements.md) for full protocol specification
- [docs/ARCHITECTURE.md](../../../../docs/ARCHITECTURE.md) for adapter architecture
