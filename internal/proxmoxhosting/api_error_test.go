//go:build !integration

package proxmoxhosting

import ()

// apiError is returned by the Proxmox API client.
type apiError struct {
	Code    int
	Message string
}

func (e *apiError) Error() string { return e.Message }
