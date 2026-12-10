package config

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const referenceBackupYAML = `        backup:
          profile_id: offline-v1
          storage_container: backups
          world_format: anvil
          data_sets:
            - {data_set_id: world, relative_paths: [world, world_nether], required: true, maximum_bytes: 1048576}
          validation_checks:
            - {check_id: level-dat, check_version: "1"}
`

const backupStagingYAML = `  backup_staging:
    path: backup-staging
    max_staging_bytes: 4194304
    transfer_lifetime: 2m
    artifact_lifetime: 1h
`

// referenceBackupConfig returns the valid config with a reference backup
// block and, when staging is set, the controller staging block.
func referenceBackupConfig(staging string) string {
	input := strings.Replace(validConfig, "controller:\n  mode: local\n", "controller:\n  mode: local\n"+staging, 1)
	return input + referenceLifecycleYAML + referenceBackupYAML
}

func TestParseReferenceBackupProfileAndStaging(t *testing.T) {
	value, err := Parse(strings.NewReader(referenceBackupConfig(backupStagingYAML)))
	if err != nil {
		t.Fatal(err)
	}
	backup := value.Servers[1].Lifecycle.Reference.Backup
	if backup == nil || backup.ProfileID != "offline-v1" || backup.StorageContainer != "backups" || backup.WorldFormat != "anvil" {
		t.Fatalf("reference backup decoded as %+v", backup)
	}
	want := ReferenceBackupDataSet{DataSetID: "world", RelativePaths: []string{"world", "world_nether"}, Required: true, MaximumBytes: 1048576}
	if len(backup.DataSets) != 1 || backup.DataSets[0].DataSetID != want.DataSetID || len(backup.DataSets[0].RelativePaths) != 2 ||
		backup.DataSets[0].MaximumBytes != want.MaximumBytes || !backup.DataSets[0].Required {
		t.Fatalf("data sets = %+v", backup.DataSets)
	}
	if len(backup.ValidationChecks) != 1 || backup.ValidationChecks[0] != (ReferenceReadinessCheck{CheckID: "level-dat", CheckVersion: "1"}) {
		t.Fatalf("validation checks = %+v", backup.ValidationChecks)
	}
	staging := value.Controller.BackupStaging
	transfer, artifact, err := staging.Lifetimes()
	if err != nil || transfer != 2*time.Minute || artifact != time.Hour || staging.MaxStagingBytes != 4194304 {
		t.Fatalf("staging = %+v, lifetimes %v %v %v", staging, transfer, artifact, err)
	}
	if got, want := staging.ResolvePath(filepath.Join("etc", "controller.yaml")), filepath.Join("etc", "backup-staging"); got != want {
		t.Fatalf("relative staging path resolved to %q", got)
	}
}

func TestValidateRequiresBackupStagingForReferenceBackup(t *testing.T) {
	_, err := Parse(strings.NewReader(referenceBackupConfig("")))
	want := "controller.backup_staging is required when a server sets lifecycle.reference.backup"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Parse error = %v, want %q", err, want)
	}
}

func TestValidateAcceptsBackupStagingWithoutReferenceBackup(t *testing.T) {
	input := strings.Replace(validConfig, "controller:\n  mode: local\n", "controller:\n  mode: local\n"+backupStagingYAML, 1)
	if _, err := Parse(strings.NewReader(input)); err != nil {
		t.Fatal(err)
	}
}

func TestValidateRejectsInvalidBackupStaging(t *testing.T) {
	for _, tc := range []struct {
		name, old, replacement, want string
	}{
		{"remote path", "path: backup-staging", "path: s3://bucket", "controller.backup_staging.path must be a non-empty local path"},
		{"zero budget", "max_staging_bytes: 4194304", "max_staging_bytes: 0", "controller.backup_staging.max_staging_bytes must be 1-9007199254740991"},
		{"unsafe budget", "max_staging_bytes: 4194304", "max_staging_bytes: 9007199254740992", "controller.backup_staging.max_staging_bytes must be 1-9007199254740991"},
		{"long transfer", "transfer_lifetime: 2m", "transfer_lifetime: 6m", backupLifetimeProblem},
		{"short artifact", "artifact_lifetime: 1h", "artifact_lifetime: 1m", backupLifetimeProblem},
		{"bad duration", "artifact_lifetime: 1h", "artifact_lifetime: soon", backupLifetimeProblem},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(strings.NewReader(referenceBackupConfig(strings.Replace(backupStagingYAML, tc.old, tc.replacement, 1))))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Parse error = %v, want %q", err, tc.want)
			}
		})
	}
}

const backupLifetimeProblem = "controller.backup_staging lifetimes must be durations with transfer_lifetime 1ns-5m and artifact_lifetime at least transfer_lifetime"

func TestValidateRejectsInvalidReferenceBackup(t *testing.T) {
	const label = "lifecycle.reference.backup"
	const dataSet = `            - {data_set_id: world, relative_paths: [world, world_nether], required: true, maximum_bytes: 1048576}`
	for _, tc := range []struct {
		name, old, replacement, want string
	}{
		{"blank profile", "profile_id: offline-v1", "profile_id: ' '", label + ".profile_id must be 1-200 characters"},
		{"no container", "storage_container: backups", "storage_container: ''", label + ".storage_container must be 1-500 characters"},
		{"long world format", "world_format: anvil", "world_format: " + strings.Repeat("w", 201), label + ".world_format must be at most 200 characters"},
		{"no data sets", dataSet, "            []", label + ".data_sets must list 1-64 data sets"},
		{"repeated data set", dataSet, dataSet + "\n" + dataSet, label + ".data_sets must not repeat a data_set_id"},
		{"no paths", "relative_paths: [world, world_nether]", "relative_paths: []", label + ".data_sets relative_paths must list 1-128 paths"},
		{"parent path", "relative_paths: [world, world_nether]", "relative_paths: [world, ../etc]", label + ".data_sets " + unsafePathProblem},
		{"absolute path", "relative_paths: [world, world_nether]", "relative_paths: [/world]", label + ".data_sets " + unsafePathProblem},
		{"backslash path", "relative_paths: [world, world_nether]", `relative_paths: ['world\nether']`, label + ".data_sets " + unsafePathProblem},
		{"empty segment", "relative_paths: [world, world_nether]", "relative_paths: [world//region]", label + ".data_sets " + unsafePathProblem},
		{"long path", "relative_paths: [world, world_nether]", "relative_paths: [" + strings.Repeat("p", 513) + "]", label + ".data_sets " + unsafePathProblem},
		{"blank data set", "data_set_id: world", "data_set_id: ''", label + ".data_sets data_set_id must be 1-200 characters"},
		{"zero bound", "maximum_bytes: 1048576", "maximum_bytes: 0", label + ".data_sets maximum_bytes must be 1-9007199254740991"},
		{"no checks", "            - {check_id: level-dat, check_version: \"1\"}\n", "            []\n", label + ".validation_checks must contain at least one check"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := strings.Replace(referenceBackupConfig(backupStagingYAML), tc.old, tc.replacement, 1)
			_, err := Parse(strings.NewReader(input))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Parse error = %v, want %q", err, tc.want)
			}
		})
	}
}

const unsafePathProblem = "relative_paths must be relative paths of at most 512 bytes without empty, . or .. segments"

func TestValidateBoundsReferenceBackupEntries(t *testing.T) {
	var checks, sets strings.Builder
	for index := range 65 {
		checks.WriteString("            - {check_id: c" + strings.Repeat("x", index) + ", check_version: \"1\"}\n")
		sets.WriteString("            - {data_set_id: d" + strings.Repeat("x", index) + ", relative_paths: [w], maximum_bytes: 1}\n")
	}
	base := referenceBackupConfig(backupStagingYAML)
	input := strings.Replace(base, "            - {check_id: level-dat, check_version: \"1\"}\n", checks.String(), 1)
	_, err := Parse(strings.NewReader(input))
	if want := "lifecycle.reference.backup.validation_checks must list at most 64 checks"; err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Parse error = %v, want %q", err, want)
	}
	input = strings.Replace(base, "            - {data_set_id: world, relative_paths: [world, world_nether], required: true, maximum_bytes: 1048576}\n", sets.String(), 1)
	_, err = Parse(strings.NewReader(input))
	if want := "lifecycle.reference.backup.data_sets must list 1-64 data sets"; err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Parse error = %v, want %q", err, want)
	}
}

// TestValidateReferenceAllowDestroyRequiresBackup pins that server.destroy
// can be enabled only with the backup profile whose verified offline backup
// each destroy must name.
func TestValidateReferenceAllowDestroyRequiresBackup(t *testing.T) {
	const allow = "        allow_destroy: true\n"
	_, err := Parse(strings.NewReader(validConfig + referenceLifecycleYAML + allow))
	if want := "lifecycle.reference.allow_destroy requires backup"; err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Parse without backup error = %v, want %q", err, want)
	}
	parsed, err := Parse(strings.NewReader(referenceBackupConfig(backupStagingYAML) + allow))
	if err != nil {
		t.Fatal(err)
	}
	if reference := parsed.Servers[1].Lifecycle.Reference; reference == nil || !reference.AllowDestroy {
		t.Fatalf("parsed reference lifecycle = %+v, want allow_destroy", reference)
	}
}
