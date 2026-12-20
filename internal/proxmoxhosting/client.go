package proxmoxhosting

import (
	"context"
	"sync"
	"testing"
)

// Client is the interface for Proxmox API operations.
type Client interface {
	// GetVM retrieves VM status and configuration by exact VMID.
	GetVM(ctx context.Context, vmid int) (*VMMetadata, error)

	// StartVM starts only an already-existing VM (no creation).
	StartVM(ctx context.Context, vmid int) error

	// StopVM stops a running VM with explicit retain decision from GSC.
	StopVM(ctx context.Context, vmid int, retain *bool) error

	// AddExistingVM marks a VM as existing for test purposes.
	AddExistingVM(vmID int)

	// RemoveExistingVM removes a VM from the existing set for test purposes.
	RemoveExistingVM(vmID int)
}

// fakeClient implements Client for testing with scripted control.
type fakeClient struct {
	mu       sync.Mutex
	existing map[int]bool // Track which VMs exist for tests
}

var _ Client = (*fakeClient)(nil)

func newFakeClient(t testing.TB) *fakeClient {
	t.Helper()
	fc := &fakeClient{
		existing: make(map[int]bool),
	}
	return fc
}

// AddExistingVM marks a VM as existing for test purposes.
func (fc *fakeClient) AddExistingVM(vmID int) {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	fc.existing[vmID] = true
}

// RemoveExistingVM removes a VM from the existing set for test purposes.
func (fc *fakeClient) RemoveExistingVM(vmID int) {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	delete(fc.existing, vmID)
}

// GetVM retrieves VM status and configuration by exact VMID.
func (fc *fakeClient) GetVM(ctx context.Context, vmid int) (*VMMetadata, error) {
	fc.mu.Lock()
	_, exists := fc.existing[vmid]
	fc.mu.Unlock()

	if !exists {
		return nil, &errorResponse{
			code:    -1,
			message: "VMID does not exist.",
		}
	}

	// Return mock VM metadata
	return &VMMetadata{
		Vmid:     vmid,
		State:    "running",
		CPUCount: 1,
		MemoryMB: 1024,
	}, nil
}

// StartVM starts only an already-existing VM (no creation).
func (fc *fakeClient) StartVM(ctx context.Context, vmid int) error {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	if _, exists := fc.existing[vmid]; !exists {
		return &errorResponse{
			code:    -1,
			message: "cannot start: VM does not exist",
		}
	}

	// Simulate async start by updating state to running
	fc.mu.Lock()
	if _, exists := fc.existing[vmid]; exists {
		fc.existing[vmid] = true // Keep as existing but assume started
	}
	fc.mu.Unlock()

	return nil
}

// StopVM stops a running VM with explicit retain decision from GSC.
func (fc *fakeClient) StopVM(ctx context.Context, vmid int, retain *bool) error {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	if _, exists := fc.existing[vmid]; !exists {
		return &errorResponse{
			code:    -1,
			message: "cannot stop: VM does not exist",
		}
	}

	// Simulate async stop - keep existing marker for reconciliation
	return nil
}

// errorResponse is a fake PVEAPIClient error for test simulation.
type errorResponse struct {
	code    int
	message string
}

func (e *errorResponse) Error() string {
	return e.message
}
