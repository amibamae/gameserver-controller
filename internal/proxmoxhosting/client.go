package proxmoxhosting

import (
	"context"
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
