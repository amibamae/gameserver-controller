package config

import (
	"errors"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	proxmoxNodePattern = regexp.MustCompile("^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$")
	stagingUnitPattern = regexp.MustCompile("^[A-Za-z0-9_][A-Za-z0-9_.@:\\\\-]{0,246}\\.service$")
)

// StagingAttachment pins an existing Proxmox VM and game service for the
// supervised staging attachment check.
type StagingAttachment struct {
	Endpoint        string `yaml:"endpoint"`
	Node            string `yaml:"node"`
	VMID            int    `yaml:"vm_id"`
	VMName          string `yaml:"vm_name"`
	UnitID          string `yaml:"unit_id"`
	ReleaseID       string `yaml:"release_id"`
	ProxmoxTokenRef string `yaml:"proxmox_token_ref"`
}

// Validate checks the attachment pins without resolving any credentials.
func (s StagingAttachment) Validate() error {
	switch {
	case !validStagingEndpoint(s.Endpoint):
		return errors.New("endpoint must be an HTTPS origin with optional /api2/json path")
	case !proxmoxNodePattern.MatchString(s.Node):
		return errors.New("node must be a valid Proxmox node name")
	case s.VMID < 100 || s.VMID > 999999999:
		return errors.New("vm_id must be between 100 and 999999999")
	case !validAttachmentIdentity(s.VMName):
		return errors.New("vm_name must be a nonempty identity of at most 200 characters")
	case !stagingUnitPattern.MatchString(s.UnitID):
		return errors.New("unit_id must be a systemd service unit name")
	case !validAttachmentIdentity(s.ReleaseID):
		return errors.New("release_id must be a nonempty identity of at most 200 characters")
	case !validSystemdCredentialReference(s.ProxmoxTokenRef):
		return errors.New("proxmox_token_ref must reference a systemd credential as systemd-credential://NAME")
	}
	return nil
}

func validStagingEndpoint(raw string) bool {
	endpoint, err := url.Parse(raw)
	if err != nil || endpoint.Scheme != "https" || endpoint.User != nil {
		return false
	}
	if strings.ContainsAny(raw, "?#") || endpoint.RawPath != "" {
		return false
	}
	if endpoint.Path != "" && endpoint.Path != "/" && endpoint.Path != "/api2/json" {
		return false
	}
	return validStagingHost(endpoint.Hostname()) && validStagingPort(endpoint)
}

func validStagingPort(endpoint *url.URL) bool {
	if strings.HasSuffix(endpoint.Host, ":") {
		return false
	}
	port := endpoint.Port()
	if port == "" {
		return true
	}
	number, err := strconv.ParseUint(port, 10, 16)
	return err == nil && number != 0
}

func validStagingHost(host string) bool {
	if address, err := netip.ParseAddr(host); err == nil {
		return address.Zone() == ""
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	return len(host) <= 253 && (proxmoxNodePattern.MatchString(host) || dnsHostnamePattern.MatchString(host))
}

func validAttachmentIdentity(value string) bool {
	if value == "" || len(value) > 4*200 || !utf8.ValidString(value) {
		return false
	}
	return utf8.RuneCountInString(value) <= 200 &&
		strings.TrimSpace(value) == value && strings.IndexFunc(value, unicode.IsControl) < 0
}

func validateStagingAttachment(problems *[]string, label string, server ServerProfile, environment Environment) {
	attachment := server.StagingAttachment
	if attachment == nil {
		return
	}
	label += ".staging_attachment"
	requireConfig(problems, environment.Classification == "staging", label+" requires a staging environment")
	requireConfig(problems, environment.ProductionBackupAccess == "none", label+" requires production_backup_access: none")
	requireConfig(problems, server.Lifecycle.Reference == nil, label+" forbids a reference lifecycle")
	requireConfig(problems, server.Network == nil, label+" forbids network configuration")
	requireConfig(problems, server.Adapters.Integration == "", label+" forbids an integration adapter")
	if err := attachment.Validate(); err != nil {
		*problems = append(*problems, label+"."+err.Error())
	}
}
