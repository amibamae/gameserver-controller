package proxmoxapi

import "fmt"

// Error implements the error interface for Proxmox API errors.
type Error struct {
	Kind   string
	Message string
	Cause  error
}

func (e *Error) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("%s: %v", e.Message, e.Cause)
	}
	return e.Message
}
