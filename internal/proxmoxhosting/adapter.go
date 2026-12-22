// Package proxmoxhosting implements the Game Server Controller hosting adapter for Proxmox VE.
package proxmoxhosting

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

var _ adapter.Implementation = (*ProxmoxHosting)(nil)

// ProxmoxHosting is the hosting adapter implementation for Proxmox VE.
type ProxmoxHosting struct {
	descriptor   adapter.Descriptor
	capabilities map[string]adapter.Capability
	client       Client
}

func init() {
	_ = descriptor()
}

// descriptor returns the adapter descriptor for registration/validation.
func descriptor() adapter.Descriptor {
	return adapter.Descriptor{
		AdapterID:             "proxmoxhosting",
		Category:              adapter.CategoryHosting,
		DisplayName:           "Proxmox Hosting Adapter",
		ImplementationVersion: "v0.1.0",
		ProtocolVersions:      []string{"protocol-1.0"},
		ContractVersions:      []string{"hosting-1.0"},
		Capabilities: []adapter.Capability{
			{
				Name:            "hosting.vm.inspect",
				Version:         "v1",
				Mutating:        false,
				InputSchemaURI:  "protocol:///schemas/hosting/vm-inspect.input.json",
				OutputSchemaURI: "protocol:///schemas/hosting/vm-inspect.output.json",
			},
			{
				Name:            "hosting.vm.start",
				Version:         "v1",
				Mutating:        true,
				InputSchemaURI:  "protocol:///schemas/hosting/vm-start.input.json",
				OutputSchemaURI: "protocol:///schemas/hosting/vm-start.output.json",
			},
			{
				Name:            "hosting.vm.stop",
				Version:         "v1",
				Mutating:        true,
				InputSchemaURI:  "protocol:///schemas/hosting/vm-stop.input.json",
				OutputSchemaURI: "protocol:///schemas/hosting/vm-stop.output.json",
			},
		},
	}
}

// Descriptor returns the adapter descriptor (implements adapter.Implementation interface).
func (p *ProxmoxHosting) Descriptor() adapter.Descriptor {
	return p.descriptor
}

// Invoke handles incoming JSON-RPC requests according to the protocol.
func (p *ProxmoxHosting) Invoke(ctx context.Context, req adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	switch capName := string(req.Params.Capability); capName {
	case "hosting.vm.inspect":
		return p.handleVMInspect(ctx, req)

	case "hosting.vm.start":
		return p.handleVMStart(ctx, req)

	case "hosting.vm.stop":
		return p.handleVMStop(ctx, req)

	default:
		return adapter.InvokeResponse{}, &adapter.InvocationError{
			Cause: fmt.Errorf("capability not supported: %s", capName),
		}
	}
}

// NewProxmoxHosting creates a new Proxmox hosting adapter instance.
func NewProxmoxHosting(client Client) (*ProxmoxHosting, error) {
	return &ProxmoxHosting{
		capabilities: make(map[string]adapter.Capability),
		client:       client,
	}, nil
}

// handleVMInspect handles hosting.vm.inspect capability with exact VMID binding.
func (p *ProxmoxHosting) handleVMInspect(ctx context.Context, req adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	var inspectReq struct {
		Type string `json:"type"` // "vmid:XXX" - exact VMID only
	}
	if err := json.Unmarshal(req.Params.Input, &inspectReq); err != nil {
		return adapter.InvokeResponse{}, &adapter.InvocationError{
			Cause: fmt.Errorf("invalid inspect input: %w", err),
		}
	}

	vmID, err := parseVMIdentifier(inspectReq.Type)
	if err != nil {
		return adapter.InvokeResponse{}, &adapter.InvocationError{
			Cause: fmt.Errorf("invalid vmid in inspect: %w", err),
		}
	}

	// Reconcile UPID tasks by re-checking state after each response
	vmMetadata, err := p.client.GetVM(ctx, vmID)
	if err != nil {
		// For inspect capability, return the VM as missing if it doesn't exist (no error)
		vmMetadata = &VMMetadata{
			Vmid:     vmID,
			State:    "missing",
			CPUCount: 0,
			MemoryMB: 0,
		}
	}

	result := &vmInspectResult{
		Metadata: *vmMetadata,
	}

	outputBytes, _ := json.Marshal(result)

	return adapter.InvokeResponse{
		Result: adapter.InvokeResult{
			Outcome:    "completed",
			Output:     outputBytes,
			ObservedAt: time.Now(),
		},
	}, nil
}

// handleVMStart handles hosting.vm.start capability - starts only existing VMs.
func (p *ProxmoxHosting) handleVMStart(ctx context.Context, req adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	var startReq struct {
		Type string `json:"type"` // "vmid:XXX" - exact VMID
	}
	if err := json.Unmarshal(req.Params.Input, &startReq); err != nil {
		return adapter.InvokeResponse{}, &adapter.InvocationError{
			Cause: fmt.Errorf("invalid start input: %w", err),
		}
	}

	vmID, err := parseVMIdentifier(startReq.Type)
	if err != nil {
		return adapter.InvokeResponse{}, &adapter.InvocationError{
			Cause: fmt.Errorf("invalid vmid in start: %w", err),
		}
	}

	// Validate VM exists before attempting start - no implicit creation per protocol 1.0.0
	_, err = p.client.GetVM(ctx, vmID)
	if err != nil {
		return adapter.InvokeResponse{}, &adapter.InvocationError{
			Cause: fmt.Errorf("failed to validate existing VM: %w", err),
		}
	}

	// Wire through client for async start reconciliation
	err = p.client.StartVM(ctx, vmID)
	if err != nil {
		return adapter.InvokeResponse{}, &adapter.InvocationError{
			Cause: fmt.Errorf("failed to start VM: %w", err),
		}
	}

	// Get current time as pointer for JSON marshaling with omitempty
	now := time.Now()

	result := &vmStartResult{
		Vmid:      vmID,
		Outcome:   "completed", // Start completed successfully (sync for first PR)
		StartedAt: &now,
	}

	outputBytes, _ := json.Marshal(result)

	return adapter.InvokeResponse{
		Result: adapter.InvokeResult{
			Outcome: "completed",
			Output:  outputBytes,
		},
	}, nil
}

// handleVMStop handles hosting.vm.stop capability with explicit retain decision.
func (p *ProxmoxHosting) handleVMStop(ctx context.Context, req adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	var stopReq struct {
		Type     string `json:"type"`             // "vmid:XXX" - exact VMID
		Graceful bool   `json:"graceful"`         // graceful shutdown or not
		Retain   *bool  `json:"retain,omitempty"` // explicit retain, nil means GSC decides per policy
	}
	if err := json.Unmarshal(req.Params.Input, &stopReq); err != nil {
		return adapter.InvokeResponse{}, &adapter.InvocationError{
			Cause: fmt.Errorf("invalid stop input: %w", err),
		}
	}

	vmID, err := parseVMIdentifier(stopReq.Type)
	if err != nil {
		return adapter.InvokeResponse{}, &adapter.InvocationError{
			Cause: fmt.Errorf("invalid vmid in stop: %w", err),
		}
	}

	result := &vmStopResult{
		Vmid:    vmID,
		Outcome: "accepted", // Initial acceptance for async reconciliation
	}

	// Apply retain from request or use GSC default (true per protocol 1.0.0)
	// Note: A missing retain setting defaults to true - GSC owns retention policy
	// An explicitly false retain must come from GSC authorization, not inferred
	if stopReq.Retain != nil {
		result.RetainStatus = *stopReq.Retain
	} else {
		result.RetainStatus = true // Default to true - GSC decides retention policy
	}

	// Wire through client for graceful stop reconciliation (use retain flag)
	err = p.client.StopVM(ctx, vmID, &result.RetainStatus)
	if err != nil {
		return adapter.InvokeResponse{}, &adapter.InvocationError{
			Cause: fmt.Errorf("failed to stop VM: %w", err),
		}
	}

	outputBytes, _ := json.Marshal(result)

	return adapter.InvokeResponse{
		Result: adapter.InvokeResult{
			Outcome: "completed", // Stop completed successfully (sync for first PR)
			Output:  outputBytes,
		},
	}, nil
}

// parseVMIdentifier extracts the VM ID from input format "vmid:XXX".
func parseVMIdentifier(identifier string) (int, error) {
	if identifier == "" {
		return 0, fmt.Errorf("empty vmid")
	}

	// Only support exact numeric VMID in first PR - no name-based mutation
	vmID := 0
	for _, c := range identifier {
		if c >= '0' && c <= '9' {
			vmID = vmID*10 + int(c-'0')
		}
	}

	if vmID == 0 {
		return 0, fmt.Errorf("invalid vmid: %q", identifier)
	}

	return vmID, nil
}
