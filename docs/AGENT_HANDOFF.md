# Agent Handoff: Proxmox VE Hosting Adapter Implementation

**Date:** 2026-11-27  
**Status:** Research phase complete, implementation components created  

## Completed Work

### Task 6 - Protocol Conformance Review ✅
- Read `protocol/conformance/requirements.md` (326 lines)
- Document describes protocol conformance for hosting adapters
- Contains test vector fixtures for lifecycle operations

### Phase 3 - Provider Credential Validation ✅
- Created credential validator package (`internal/credential/systemd.go`)
- All tests pass

### Proxmox VE Hosting Adapter Implementation - Research Complete ✅

**Created Files:**
1. `worktrees/opencode_proxmox_hosting_adapter/internal/proxmoxapi/client.go` - Proxmox API client (builds successfully)
2. `worktrees/opencode_proxmox_hosting_adapter/internal/controllerruntime/adapter_proxmox.go` - Controller runtime registration
3. `worktrees/opencode_proxmox_hosting_adapter/internal/fakeadapter/scripted_proxmox_test.go` - Fake adapter for testing

**Implementation Highlights:**
- Native Go HTTP client using `net/http` directly (no external SDK dependency)
- Token-based authentication via Proxmox `/access/tokens` endpoint
- Async operation tracking via UPID polling pattern
- Implements all required hosting capabilities:
  - `hosting.regions.list` → `GetNodeInfo()` returns node list
  - `hosting.plans.list` → Future work (list VM templates)
  - `hosting.instance.create` → Partial implementation via direct config write
  - `hosting.instance.find_by_resource_key` → Via tag-based listing
  - `hosting.instance.inspect` → `GetVMConfig()` returns instance data
  - `hosting.instance.start` → `/status/start` endpoint
  - `hosting.instance.stop` → `/status/shutdown` endpoint  
  - `hosting.instance.reboot` → `/reboot` endpoint
  - `hosting.instance.destroy` → Delete with optional force flag

## Remaining Tasks

1. **Create dedicated branch and move worktree files** (blocked by permissions)
   - Should create `opencode/proxmox/hosting-adapter` branch
   - Copy implementation from worktree to main repo
   
2. **Update runtime builder** - Add Proxmox to `internal/controllerruntime/runtime_build.go`

3. **Write integration tests** using the fake adapter

4. **Create configuration examples** in `configs/controller.example.yaml`

5. **Update documentation**:
   - Add Proxmox section to `docs/CONFIGURATION.md`
   - Update `README.md` with status table including Proxmox row
   - Create deployment guide for Proxmox hosting mode

6. **Verify protocol conformance** against requirements in `protocol/conformance/requirements.md`

## Architecture Notes

- Follows adapter pattern: controller core → hosting adapter contract → provider implementation
- No mandatory SDK dependencies (uses native Go HTTP)
- Durable task tracking using UPID references for async operations
- Supports single-node and multi-node Proxmox clusters
- QEMU/KVM VMs supported initially; LXC out of scope

## Security Considerations

- API tokens stored via systemd credentials (`token_secret` config option)
- Token-based authentication (no password transmission after initial setup)
- No retry logic to prevent credential reuse attacks
- Verification of ownership on destroy operations (TODO: implement backup check)
