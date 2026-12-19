//go:build !integration

package proxmoxhosting

import (
	"context"
	"testing"
)

// fakeProxmoxClient is a scripted fake for offline testing without real Proxmox cluster.
type fakeProxmoxClient struct {
	t             *testing.T
	calls         map[string]int
	existingVMs   map[int]bool
	stoppedVMs    map[int]int // count how many times each VM was stopped
	failNextGet   bool
	failNextStart bool
	failNextStop  bool
}

func newFakeClient(t *testing.T) Client {
	return &fakeProxmoxClient{
		t:           t,
		calls:       make(map[string]int),
		existingVMs: make(map[int]bool),
		stoppedVMs:  make(map[int]int),
	}
}

// AddExistingVM marks a VM as existing for start tests.
func (f *fakeProxmoxClient) AddExistingVM(vmID int) {
	f.existingVMs[vmID] = true
}

// RemoveExistingVM removes a VM from existing set (for testing).
func (f *fakeProxmoxClient) RemoveExistingVM(vmID int) {
	delete(f.existingVMs, vmID)
}

// GetVM returns metadata for existing VMs.
func (f *fakeProxmoxClient) GetVM(ctx context.Context, vmid int) (*VMMetadata, error) {
	f.calls["GetVM"]++
	if f.failNextGet {
		f.failNextGet = false
		return nil, &apiError{Code: 500, Message: "simulated failure"}
	}

	if !f.existingVMs[vmid] {
		return &VMMetadata{Vmid: vmid, State: "missing"}, nil // VM does not exist
	}

	return &VMMetadata{
		Vmid:     vmid,
		State:    "running",
		CPUCount: 2,
		MemoryMB: 512 * 1024 * 1024,
	}, nil
}

// StartVM starts only existing VMs (no creation per protocol 1.0.0).
func (f *fakeProxmoxClient) StartVM(ctx context.Context, vmid int) error {
	f.calls["StartVM"]++
	if f.failNextStart {
		f.failNextStart = false
		return &apiError{Code: 500, Message: "simulated start failure"}
	}

	if !f.existingVMs[vmid] {
		return &apiError{Code: 404, Message: "vm not found"}
	}

	f.existingVMs[vmid] = true // VM is now running after successful start
	return nil
}

// StopVM stops a running VM with explicit retain from GSC.
func (f *fakeProxmoxClient) StopVM(ctx context.Context, vmid int, retain *bool) error {
	f.calls["StopVM"]++
	if f.failNextStop {
		f.failNextStop = false
		return &apiError{Code: 500, Message: "simulated stop failure"}
	}

	f.stoppedVMs[vmid]++

	// GSC owns explicit retain decision - Proxmox never infers authorization
	if retain != nil {
		// Use explicit retain value from request
	} else {
		// Default to retain=true per protocol 1.0.0 (GSC decides retention policy)
	}

	return nil
}

func TestNewFakeClient(t *testing.T) {
	client := newFakeClient(t)
	if _, ok := client.(*fakeProxmoxClient); !ok {
		t.Errorf("expected fakeProxmoxClient")
	}
}
