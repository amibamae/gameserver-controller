package config

import (
	"reflect"
	"strings"
	"testing"
)

const referenceRestoreYAML = `        restore:
          compatibility_check_ids: [world.format]
          restore_check_ids: [world.loaded, level-dat]
`

func TestParseReferenceRestore(t *testing.T) {
	parsed, err := Parse(strings.NewReader(referenceBackupConfig(backupStagingYAML) + referenceRestoreYAML))
	if err != nil {
		t.Fatal(err)
	}
	want := &ReferenceRestore{CompatibilityCheckIDs: []string{"world.format"}, RestoreCheckIDs: []string{"world.loaded", "level-dat"}}
	if got := parsed.Servers[1].Lifecycle.Reference.Restore; !reflect.DeepEqual(got, want) {
		t.Fatalf("restore = %+v, want %+v", got, want)
	}
}

func TestProvisionFromBackupIsAnExplicitTestEnvironmentOption(t *testing.T) {
	const option = "          provision_from_backup: true\n"
	const refused = "lifecycle.reference.restore.provision_from_backup requires a staging or testing environment"
	withRestore := referenceBackupConfig(backupStagingYAML) + referenceRestoreYAML
	for _, tc := range []struct {
		name, classification, option, want string
		enabled                            bool
	}{
		{"off by default", "staging", "", "", false},
		{"staging", "staging", option, "", true},
		{"testing", "testing", option, "", true},
		{"production", "production", option, refused, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := strings.Replace(withRestore, "classification: staging", "classification: "+tc.classification, 1) + tc.option
			parsed, err := Parse(strings.NewReader(input))
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("Parse error = %v, want %q", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := parsed.Servers[1].Lifecycle.Reference.Restore.ProvisionFromBackup; got != tc.enabled {
				t.Fatalf("provision_from_backup = %v, want %v", got, tc.enabled)
			}
		})
	}
}

// TestProvisionFromBackupNeedsALongArtifactLifetime refuses staged bytes that
// could expire while the new instance starts, only when the option is on.
func TestProvisionFromBackupNeedsALongArtifactLifetime(t *testing.T) {
	const option = "          provision_from_backup: true\n"
	const refused = "controller.backup_staging.artifact_lifetime must be at least 10m when a server sets lifecycle.reference.restore.provision_from_backup"
	base := referenceBackupConfig(backupStagingYAML) + referenceRestoreYAML
	for _, tc := range []struct {
		name, lifetime, option string
		refused                bool
	}{
		{"shortest allowed", "10m", option, false},
		{"too short", "9m59s", option, true},
		{"short with the option off", "9m59s", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(strings.NewReader(strings.Replace(base, "artifact_lifetime: 1h", "artifact_lifetime: "+tc.lifetime, 1) + tc.option))
			if got := err != nil && strings.Contains(err.Error(), refused); got != tc.refused || (err != nil) != tc.refused {
				t.Fatalf("Parse error = %v, want refusal %v", err, tc.refused)
			}
		})
	}
}

func TestValidateRejectsInvalidReferenceRestore(t *testing.T) {
	const label = "lifecycle.reference.restore"
	withBackup := referenceBackupConfig(backupStagingYAML) + referenceRestoreYAML
	for _, tc := range []struct {
		name, input, old, replacement, want string
	}{
		{"no backup", validConfig + referenceLifecycleYAML + referenceRestoreYAML, "", "", label + " requires backup"},
		{"no compatibility checks", withBackup, "[world.format]", "[]", label + ".compatibility_check_ids must list 1-64 check IDs"},
		{"blank restore check", withBackup, "[world.loaded, level-dat]", "[world.loaded, ' ']", label + ".restore_check_ids entries must be 1-200 characters"},
		{"repeated restore check", withBackup, "[world.loaded, level-dat]", "[world.loaded, world.loaded]", label + ".restore_check_ids must not repeat a check ID"},
		{"too many checks", withBackup, "[world.format]", "[" + strings.Repeat("a,", 64) + "b]", label + ".compatibility_check_ids must list 1-64 check IDs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(strings.NewReader(strings.Replace(tc.input, tc.old, tc.replacement, 1)))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Parse error = %v, want %q", err, tc.want)
			}
		})
	}
}
