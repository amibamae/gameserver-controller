package proxmoxhosting

import (
	"encoding/json"
	"time"
)

// VMMetadata holds VM state information for the hosting adapter.
type VMMetadata struct {
	Vmid       int       `json:"vmid"`
	Hostname   string    `json:"hostname,omitempty"`
	State      string    `json:"state,omitempty"` // running, stopped, missing
	CPUCount   int       `json:"cpu_count,omitempty"`
	MemoryMB   uint64    `json:"memory_mb,omitempty"`
	DiskSizeGB uint64    `json:"disk_size_gb,omitempty"`
	CreatedAt  time.Time `json:"created_at,omitempty"`
	UpdatedAt  time.Time `json:"updated_at,omitempty"`
}

// vmInspectResult is the inspect capability output.
type vmInspectResult struct {
	Metadata VMMetadata `json:"metadata"`
}

// vmStartResult is the start capability output.
type vmStartResult struct {
	Vmid      int        `json:"vmid"`
	Outcome   string     `json:"outcome"`
	StartedAt *time.Time `json:"started_at,omitempty"`
}

// vmStopResult is the stop capability output with explicit retain status.
type vmStopResult struct {
	Vmid         int        `json:"vmid"`
	Outcome      string     `json:"outcome"` // "accepted", "completed", "outcome_unknown"
	RetainStatus bool       `json:"retain,omitempty"`
	StoppedAt    *time.Time `json:"stopped_at,omitempty"`
}

// VMStopRequest is the input for stop capability.
type VMStopRequest struct {
	Type     string `json:"type"`             // "vmid:XXX" - exact VMID only
	Graceful bool   `json:"graceful"`         // use graceful shutdown or not
	Retain   *bool  `json:"retain,omitempty"` // explicit retain decision, nil means GSC decides
}

// ParseVMRequest parses the request type (only vmid supported in first PR).
func ParseVMRequest(input []byte) (int, error) {
	var req struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(input, &req); err != nil {
		return 0, err
	}

	vmID, err := parseInteger(req.Type)
	return vmID, err
}

// VmidParse parses an exact VMID from the input format "vmid:XXX".
func parseInteger(s string) (int, error) {
	if s == "" {
		return 0, errEmpty
	}
	result := 0
	for _, c := range s {
		if c >= '0' && c <= '9' {
			result = result*10 + int(c-'0')
		}
	}
	return result, nil
}

var (
	errEmpty = errInvalid{Message: "empty string", Err: nil}
)

// errInvalid is a generic invalid input error.
type errInvalid struct {
	Message string
	Err     error
}

func (e errInvalid) Error() string { return e.Message }
