package stagingobserver

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	adapterIDPattern = regexp.MustCompile(`^[a-z][a-z0-9.-]{1,159}$`)
	proxmoxNode      = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
)

// Pins binds the two observers to the same immutable guest, service, and
// release identities in the staging attachment configuration.
type Pins struct {
	ServerID           string `json:"server_id"`
	EnvironmentID      string `json:"environment_id"`
	HostingAdapterID   string `json:"hosting_adapter_id"`
	InstanceID         string `json:"instance_id"`
	UnitID             string `json:"unit_id"`
	ReleaseID          string `json:"release_id"`
	ExecutionAdapterID string `json:"execution_adapter_id"`
	GameAdapterID      string `json:"game_adapter_id"`
}

func validatePins(protocolVersion string, p Pins) error {
	switch {
	case protocolVersion != supportedProtocol:
		return errors.New("unsupported staging observer protocol version")
	case !validIdentity(p.ServerID, 200) || !validIdentity(p.EnvironmentID, 200):
		return errors.New("valid staging observer server and environment IDs are required")
	case !validAdapterIDs(p):
		return errors.New("distinct valid staging observer adapter IDs are required")
	case !validInstanceID(p.InstanceID):
		return errors.New("staging observer instance ID must be a Proxmox node and VM ID")
	case !validIdentity(p.UnitID, 255) || !strings.HasSuffix(p.UnitID, ".service"):
		return errors.New("valid staging observer service unit ID is required")
	case !validIdentity(p.ReleaseID, 200):
		return errors.New("valid staging observer release ID is required")
	}
	return nil
}

func validIdentity(value string, maxBytes int) bool {
	if value == "" || len(value) > maxBytes || !utf8.ValidString(value) {
		return false
	}
	return strings.TrimSpace(value) == value && strings.IndexFunc(value, unicode.IsControl) < 0
}

func validAdapterIDs(p Pins) bool {
	ids := []string{p.HostingAdapterID, p.ExecutionAdapterID, p.GameAdapterID}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if seen[id] || !adapterIDPattern.MatchString(id) {
			return false
		}
		seen[id] = true
	}
	return true
}

func validInstanceID(value string) bool {
	node, vmID, found := strings.Cut(value, "/")
	if !found || !proxmoxNode.MatchString(node) {
		return false
	}
	n, err := strconv.ParseUint(vmID, 10, 32)
	return err == nil && n >= 100 && n <= 999999999 && vmID == strconv.FormatUint(n, 10)
}

func (p Pins) resource(adapterID, kind, id string) map[string]any {
	return map[string]any{
		"adapter_id": adapterID, "environment_id": p.EnvironmentID, "resource_kind": kind, "external_id": id,
	}
}

func (p Pins) target() map[string]any {
	return map[string]any{
		"server_id": p.ServerID, "environment_id": p.EnvironmentID,
		"instance_ref": p.resource(p.HostingAdapterID, "instance", p.InstanceID),
	}
}
