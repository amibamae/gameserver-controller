package config

import (
	"strings"
	"testing"
)

const attachmentYAML = `    staging_attachment:
      endpoint: https://pve.example.invalid:8006/api2/json
      node: staging-pve
      vm_id: 410
      vm_name: staging-paper
      unit_id: staging-paper.service
      release_id: paper-1.21.1
      proxmox_token_ref: systemd-credential://proxmox-staging-token
`

func TestParseStagingAttachment(t *testing.T) {
	value := configWithStagingAttachment(t)
	want := StagingAttachment{
		Endpoint: "https://pve.example.invalid:8006/api2/json", Node: "staging-pve", VMID: 410,
		VMName: "staging-paper", UnitID: "staging-paper.service", ReleaseID: "paper-1.21.1",
		ProxmoxTokenRef: "systemd-credential://proxmox-staging-token",
	}
	if value.Servers[0].StagingAttachment != nil || *value.Servers[1].StagingAttachment != want {
		t.Fatal("staging attachment pins were not decoded on the intended profile")
	}
}

func TestValidateStagingAttachmentRejectsUnsafeProfiles(t *testing.T) {
	tests := []struct {
		name   string
		change func(*Config)
		want   string
	}{
		{"production", func(value *Config) { value.Servers[1].EnvironmentID = "production" }, "requires a staging environment"},
		{"testing", func(value *Config) { value.Environments[1].Classification = "testing" }, "requires a staging environment"},
		{"unknown", func(value *Config) { value.Servers[1].EnvironmentID = "missing" }, "requires a staging environment"},
		{"read only", func(value *Config) { value.Environments[1].ProductionBackupAccess = "read_only" }, "requires production_backup_access: none"},
		{"read write", func(value *Config) { value.Environments[1].ProductionBackupAccess = "read_write" }, "requires production_backup_access: none"},
		{"no access declaration", func(value *Config) { value.Environments[1].ProductionBackupAccess = "" }, "requires production_backup_access: none"},
		{"reference lifecycle", func(value *Config) { value.Servers[1].Lifecycle.Reference = &ReferenceLifecycle{} }, "forbids a reference lifecycle"},
		{"network even when disabled", func(value *Config) { value.Servers[1].Network = &ServerNetwork{JoinMode: "none"} }, "forbids network configuration"},
		{"integration", func(value *Config) { value.Servers[1].Adapters.Integration = "integration.example" }, "forbids an integration adapter"},
		{"inline token", func(value *Config) { value.Servers[1].StagingAttachment.ProxmoxTokenRef = "synthetic-private-input" }, ".proxmox_token_ref must reference a systemd credential as systemd-credential://NAME"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			value := configWithStagingAttachment(t)
			tc.change(&value)
			want := " - servers[1].staging_attachment"
			if !strings.HasPrefix(tc.want, ".") {
				want += " "
			}
			want += tc.want
			err := Validate(value)
			if err == nil || !strings.Contains("\n"+err.Error()+"\n", "\n"+want+"\n") {
				t.Fatalf("configuration error = %v, want line %q", err, want)
			}
			if strings.Contains(err.Error(), "synthetic-private-input") {
				t.Fatal("configuration error includes the invalid credential input")
			}
		})
	}
}

func configWithStagingAttachment(t *testing.T) Config {
	t.Helper()
	configured := strings.Replace(validConfig, "production_backup_access: read_only", "production_backup_access: none", 1)
	value, err := Parse(strings.NewReader(configured + attachmentYAML))
	if err != nil {
		t.Fatalf("parse staging attachment: %v", err)
	}
	if value.Servers[1].StagingAttachment == nil {
		t.Fatal("staging attachment was not decoded")
	}
	return value
}

func TestStagingAttachmentEndpointValidation(t *testing.T) {
	for _, endpoint := range []string{"https://pve", "https://pve.example.invalid/", "https://pve.example.invalid:8006/api2/json", "https://127.0.0.1:8006", "https://[2001:db8::1]:8006"} {
		if !validStagingEndpoint(endpoint) {
			t.Errorf("valid HTTPS endpoint rejected: %s", endpoint)
		}
	}
	for _, endpoint := range []string{
		"", "http://pve.example.invalid", "https://", "https://:8006", "https://pve:",
		"https://pve:0", "https://pve:65536", "https://pve:invalid", "https://invalid..example",
		"https://synthetic:private@pve", "https://pve/api2/json/extra", "https://pve/%61pi2/json",
		"https://pve?#", "https://pve?", "https://pve#", "https://pve?token=synthetic", "https://pve#unexpected",
		"https://[fe80::1%25zone]:8006",
	} {
		if validStagingEndpoint(endpoint) {
			t.Errorf("invalid HTTPS endpoint accepted: %s", endpoint)
		}
	}
}

func TestStagingAttachmentPinValidation(t *testing.T) {
	tests := []struct {
		name   string
		change func(*StagingAttachment)
		want   string
	}{
		{"endpoint", func(s *StagingAttachment) { s.Endpoint = "" }, "endpoint must be an HTTPS origin with optional /api2/json path"},
		{"node", func(s *StagingAttachment) { s.Node = "../pve" }, "node must be a valid Proxmox node name"},
		{"vm_id too small", func(s *StagingAttachment) { s.VMID = 99 }, "vm_id must be between 100 and 999999999"},
		{"vm_id too large", func(s *StagingAttachment) { s.VMID = 1000000000 }, "vm_id must be between 100 and 999999999"},
		{"vm_name empty", func(s *StagingAttachment) { s.VMName = "" }, "vm_name must be a nonempty identity of at most 200 UTF-8 bytes"},
		{"vm_name padded", func(s *StagingAttachment) { s.VMName = " staging-paper " }, "vm_name must be a nonempty identity of at most 200 UTF-8 bytes"},
		{"vm_name invalid encoding", func(s *StagingAttachment) { s.VMName = "paper\xff" }, "vm_name must be a nonempty identity of at most 200 UTF-8 bytes"},
		{"unit_id", func(s *StagingAttachment) { s.UnitID = "../paper.service" }, "unit_id must be a systemd service unit name"},
		{"release_id empty", func(s *StagingAttachment) { s.ReleaseID = "" }, "release_id must be a nonempty identity of at most 200 UTF-8 bytes"},
		{"release_id control", func(s *StagingAttachment) { s.ReleaseID = "paper\n1.21" }, "release_id must be a nonempty identity of at most 200 UTF-8 bytes"},
		{"release_id overlong", func(s *StagingAttachment) { s.ReleaseID = strings.Repeat("a", 201) }, "release_id must be a nonempty identity of at most 200 UTF-8 bytes"},
		{"release_id grossly oversized", func(s *StagingAttachment) { s.ReleaseID = strings.Repeat("a", 801) }, "release_id must be a nonempty identity of at most 200 UTF-8 bytes"},
		{"credential ref", func(s *StagingAttachment) { s.ProxmoxTokenRef = "systemd-credential://../token" }, "proxmox_token_ref must reference a systemd credential as systemd-credential://NAME"},
	}
	settings := configWithStagingAttachment(t).Servers[1].StagingAttachment
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pins := *settings
			tc.change(&pins)
			if err := pins.Validate(); err == nil || err.Error() != tc.want {
				t.Fatalf("attachment validation error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestStagingAttachmentMultibyteIdentityLimit(t *testing.T) {
	pins := *configWithStagingAttachment(t).Servers[1].StagingAttachment
	atLimit := strings.Repeat("\u00e9", 100)
	pins.VMName, pins.ReleaseID = atLimit, atLimit
	if err := pins.Validate(); err != nil {
		t.Fatalf("200-byte identities were rejected: %v", err)
	}
	pins.VMName += "a"
	if err := pins.Validate(); err == nil || err.Error() != "vm_name must be a nonempty identity of at most 200 UTF-8 bytes" {
		t.Fatalf("201-byte VM name validation = %v", err)
	}
	pins.VMName, pins.ReleaseID = atLimit, atLimit+"a"
	if err := pins.Validate(); err == nil || err.Error() != "release_id must be a nonempty identity of at most 200 UTF-8 bytes" {
		t.Fatalf("201-byte release ID validation = %v", err)
	}
}
