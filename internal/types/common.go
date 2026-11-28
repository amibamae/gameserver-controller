package types

import "github.com/amibamae/gameserver-controller/internal/config"

// ResourceRef is the protocol's external resource reference.
type ResourceRef struct {
	AdapterID     string `json:"adapter_id"`
	EnvironmentID string `json:"environment_id"`
	ResourceKind  string `json:"resource_kind"`
	ExternalID    string `json:"external_id"`
}

// Instance represents a game server instance from any hosting provider.
type Instance struct {
	VmID   int      `json:"vmid,omitempty"` // Proxmox VM ID, or 0 for non-QEMU instances
	Name   string   `json:"name"`
	Status string   `json:"status"`           // running, stopped, error, etc.
	Memory string   `json:"memory,omitempty"` // Memory allocation (e.g., "4096")
	Cores  int      `json:"cores,omitempty"`  // CPU cores
	IPs    []string `json:"ips,omitempty"`    // Assigned IP addresses
	Nics   []NIC    `json:"nics,omitempty"`   // Network interface information
}

// NIC represents a network interface on a virtual instance.
type NIC struct {
	Name    string `json:"name"`              // Interface name (e.g., "eth0")
	Bridge  string `json:"bridge"`            // Bridge interface (e.g., "vmbr0")
	Model   string `json:"model"`             // Network model (e.g., "virtio")
	Address string `json:"address,omitempty"` // Assigned IP address
	MAC     string `json:"mac,omitempty"`     // MAC address
	MTU     int    `json:"mtu,omitempty"`     // MTU size
}

// InstanceStatus is the current operational status of an instance.
type InstanceStatus struct {
	VMState string `json:"vm_state"`        // The VM's state (running, stopped, etc.)
	Running bool   `json:"running"`         // Whether the instance is currently running
	Error   string `json:"error,omitempty"` // Error message if in error state
}

// ResourceRefKind represents the kind of resource being referenced.
const (
	ResourceKindInstance = "instance"
	ResourceKindZone     = "zone"
	ResourceKindRecord   = "record"
)
