package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/backupmanifest"
)

func rehearsalInput(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func checkRehearsalCommand(t *testing.T, configText, result, id, generation, digest, want string) {
	t.Helper()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "staging.yaml")
	backupPath := filepath.Join(dir, "result.json")
	if err := os.WriteFile(configPath, []byte(configText), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backupPath, []byte(result), 0600); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	err := run([]string{"rehearsal", configPath, backupPath, id, generation, digest}, &out, &stderr)
	if want == "" {
		if err != nil || out.String() != "offline rehearsal inputs match (one staging server, one VM maximum, pinned backup result)\n" {
			t.Fatalf("preflight returned %q, %v", out.String(), err)
		}
		return
	}
	if err == nil || err.Error() != want || out.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("got %v, stdout %q, stderr %q, want only %q", err, out.String(), stderr.String(), want)
	}
}

func TestRehearsalTarget(t *testing.T) {
	cfg := rehearsalInput(t, "rehearsal.yaml")
	result := rehearsalInput(t, "rehearsal-backup.json")
	digest := backupmanifest.ComputeSHA256([]byte(result))
	checkRehearsalCommand(t, cfg, result, "backup-42", "generation-7", digest, "")
	const staging = "rehearsal requires a staging target without production backup access"
	const capacity = "rehearsal requires capacity_limit and capacity_group_limit of one"
	const disabled = "disable destroy and idle shutdown for rehearsal"
	const profile = "rehearsal requires a Vultr reference profile with backup and restore"
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"production", "classification: staging, production_backup_access: none", "classification: production, production_backup_access: read_write", staging},
		{"production read", "production_backup_access: none", "production_backup_access: read_only", staging},
		{"server cap", "capacity_limit: 1", "capacity_limit: 2", capacity},
		{"group cap", "capacity_group_limit: 1", "capacity_group_limit: 2", capacity},
		{"destroy", "provider: vultr", "provider: vultr\n        allow_destroy: true", disabled},
		{"idle shutdown", "lifecycle:", "lifecycle:\n      idle_shutdown: 30m", disabled},
		{"other provider", "provider: vultr", "provider: other", profile},
		{"unversioned", "require_version_ids: true", "require_version_ids: false", "rehearsal requires versioned Wasabi storage scoped to the server prefix"},
		{"short lifetime", "artifact_lifetime: 15m", "artifact_lifetime: 9m", "rehearsal requires at least ten minutes of backup staging lifetime"},
		{"missing data set", "data_sets: [", "data_sets: [{data_set_id: nether, relative_paths: [nether], required: true, maximum_bytes: 1}, ", "backup is missing a required data set"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := strings.Replace(cfg, tc.old, tc.replacement, 1)
			checkRehearsalCommand(t, changed, result, "backup-42", "generation-7", digest, tc.want)
		})
	}
	example := readExample(t)
	checkRehearsalCommand(t, example, result, "backup-42", "generation-7", digest, staging)
	_, second, found := strings.Cut(cfg, "  - id: survival")
	if !found {
		t.Fatal("missing synthetic server")
	}
	second, _, _ = strings.Cut(second, "      reference:")
	checkRehearsalCommand(t, cfg+"\n  - id: other"+second, result, "backup-42", "generation-7", digest, "rehearsal requires exactly one staging server")
}

func TestRehearsalReadbackBudget(t *testing.T) {
	cfg := rehearsalInput(t, "rehearsal.yaml")
	result := rehearsalInput(t, "rehearsal-backup.json")
	// Two distinct data sets share staging but have independent object limits.
	cfg = strings.Replace(cfg, "maximum_bytes: 4096}]", "maximum_bytes: 4096}, "+
		"{data_set_id: nether, relative_paths: [nether], required: true, maximum_bytes: 4096}]", 1)
	before, objects, hasObjects := strings.Cut(result, `"objects": [`)
	world, after, hasEnd := strings.Cut(objects, "]")
	if !hasObjects || !hasEnd {
		t.Fatal("missing synthetic backup objects")
	}
	nether := strings.Replace(world, "backup-42/world", "backup-42/nether", 1)
	const objectLimit = "backup object exceeds Wasabi max_object_bytes"
	const stagingLimit = "backup readbacks exceed max_staging_bytes"
	for _, tc := range []struct{ name, worldBytes, netherBytes, object, staging, want string }{
		{"exact limits", "1024", "2048", "2048", "3072", ""},
		{"second object too large", "1024", "2048", "2047", "3072", objectLimit},
		{"combined readbacks too large", "1024", "2048", "2048", "3071", stagingLimit},
		{"empty readback needs a reservation", "1024", "0", "1024", "1024", stagingLimit},
		{"empty readback fits", "1024", "0", "1024", "1025", ""},
		{"completed empty readback releases reservation", "0", "1024", "1024", "1024", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := strings.Replace(cfg, "max_object_bytes: 4096", "max_object_bytes: "+tc.object, 1)
			input = strings.Replace(input, "max_staging_bytes: 4096", "max_staging_bytes: "+tc.staging, 1)
			first := strings.Replace(world, `"size_bytes": 1024`, `"size_bytes": `+tc.worldBytes, 1)
			second := strings.Replace(nether, `"size_bytes": 1024`, `"size_bytes": `+tc.netherBytes, 1)
			pinned := before + `"objects": [` + first + "," + second + "]" + after
			checkRehearsalCommand(t, input, pinned, "backup-42", "generation-7", backupmanifest.ComputeSHA256([]byte(pinned)), tc.want)
		})
	}
}

func TestRehearsalBackupIdentity(t *testing.T) {
	cfg := rehearsalInput(t, "rehearsal.yaml")
	result := rehearsalInput(t, "rehearsal-backup.json")
	digest := backupmanifest.ComputeSHA256([]byte(result))
	const identity = "backup result and manifest must match the selected operation ID"
	const generation = "backup must match the selected data generation"
	checkRehearsalCommand(t, cfg, result, "another-backup", "generation-7", digest, identity)
	checkRehearsalCommand(t, cfg, result, "backup-42", "generation-8", digest, generation)
	altered := strings.Replace(result, "test-version-2", "test-version-3", 1)
	checkRehearsalCommand(t, cfg, altered, "backup-42", "generation-7", digest, "backup result SHA-256 differs from the approved digest")

	// Even a matching file digest must not override staging and identity checks.
	const target = "backup manifest must identify the staging server and game"
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"partial", `"partial": false`, `"partial": true`, "rehearsal requires a complete offline backup ending in stopped"},
		{"duplicate field", `"partial": false`, `"partial": true, "partial": false`, "invalid server.backup result"},
		{"source", `"source_operation_id": "backup-42"`, `"source_operation_id": "other"`, identity},
		{"generation", "generation-7", "generation-6", generation},
		{"server", `"server_id": "survival"`, `"server_id": "other"`, target},
		{"source environment", `"adapter_id": "hosting.vultr", "environment_id": "rehearsal"`, `"adapter_id": "hosting.vultr", "environment_id": "other"`, "backup manifest and source instance must belong to the staging environment"},
		{"result environment", `"environment_id": "rehearsal"`, `"environment_id": "other"`, "backup result must belong to the staging environment"},
		{"bucket", "rehearsal-backups", "other-backups", "backup object must belong to the staging bucket and selected backup"},
		{"storage", "storage.staging", "storage.other", "backup object must match the staging storage profile and environment"},
		{"key", "survival/backup-42/world", "survival/other/world", "unexpected or repeated object key for the selected backup"},
		{"null version", "test-version-2", "null", "backup object requires an immutable version ID"},
		{"no version", `, "version_id": "test-version-2"`, "", "backup object requires an immutable version ID"},
		{"online", `"mode": "offline"`, `"mode": "game_native"`, "rehearsal requires a complete offline backup ending in stopped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := strings.Replace(result, tc.old, tc.replacement, 1)
			checkRehearsalCommand(t, cfg, changed, "backup-42", "generation-7", backupmanifest.ComputeSHA256([]byte(changed)), tc.want)
		})
	}
}
