package config

import (
	"strings"
	"testing"
)

const referenceLifecycleYAML = `      reference:
        provider: example
        capacity_group: staging-pool
        capacity_limit: 2
        capacity_group_limit: 1
        region_id: example-region
        plan_id: example-plan
        os: {provider_os_id: debian-13, distribution: debian, version: "13", architecture: x86_64}
        bootstrap: {source_uri: "https://example.invalid/bootstrap", revision: bootstrap-1, digest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", inputs: {}}
        game_release_id: paper-example
        release_channel: stable
        artifact_uri: "https://example.invalid/paper.jar"
        artifact_checksum: {algorithm: sha256, digest: bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb}
        unit_id: example.service
        execution_profile: service
        readiness_check_set_id: example:checks-v1
        required_checks:
          - {check_id: ping, check_version: "1"}
`

func TestParseOptionalReferenceLifecycleProfile(t *testing.T) {
	value, err := Parse(strings.NewReader(validConfig + referenceLifecycleYAML))
	if err != nil {
		t.Fatal(err)
	}
	if value.Servers[0].Lifecycle.Reference != nil {
		t.Fatal("profile without a reference block opted in to the reference lifecycle")
	}
	ref := value.Servers[1].Lifecycle.Reference
	if ref == nil {
		t.Fatal("reference profile was not decoded")
	}
	if ref.GameReleaseID != "paper-example" || ref.CapacityGroupLimit != 1 || ref.OS["version"] != "13" {
		t.Fatalf("reference profile deployment pins decoded incorrectly: release = %q, group limit = %d, OS version = %v", ref.GameReleaseID, ref.CapacityGroupLimit, ref.OS["version"])
	}
	if len(ref.RequiredChecks) != 1 || ref.RequiredChecks[0] != (ReferenceReadinessCheck{CheckID: "ping", CheckVersion: "1"}) {
		t.Fatalf("reference readiness checks = %+v", ref.RequiredChecks)
	}
}

func TestValidateRejectsIncompleteReferenceLifecycleProfile(t *testing.T) {
	const check = `          - {check_id: ping, check_version: "1"}`
	for _, tc := range []struct {
		name, old, replacement, want string
	}{
		{"capacity", "capacity_limit: 2", "capacity_limit: 0", "capacity_limit must be positive"},
		{"blank release", "release_channel: stable", "release_channel: ' '", "release_channel is required"},
		{"empty checksum", "artifact_checksum: {algorithm: sha256, digest: bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb}", "artifact_checksum: {}", "artifact_checksum must be a nonempty object"},
		{"unknown field", "provider: example", "unknown_provider: example", "decode YAML failed"},
		{"repeated check", check, check + "\n" + check, "required_checks must not repeat a check ID and version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := validConfig + strings.Replace(referenceLifecycleYAML, tc.old, tc.replacement, 1)
			_, err := Parse(strings.NewReader(input))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Parse error = %v, want %q", err, tc.want)
			}
		})
	}
}
