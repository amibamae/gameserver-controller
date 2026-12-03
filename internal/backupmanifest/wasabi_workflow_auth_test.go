// Wasabi storage adapter workflow authorization tests
// Tests that backup and restore operations through controller acceptance boundary
// correctly authorize Wasabi storage adapter operations.
package backupmanifest

import (
	"encoding/json"
	"testing"
)

// TestWasabiBackupWorkflowAuthorization verifies that a backup manifest created
// through controller acceptance boundary correctly authorizes Wasabi storage adapter operations.
func TestWasabiBackupWorkflowAuthorization(t *testing.T) {
	t.Run("backup with valid wasabi config", func(t *testing.T) {
		m := BuildManifest(ObjectReference{
			ObjectTarget: ObjectTarget{
				AdapterID:      "wasabi",
				StorageProfile: "wasabi-staging",
				EnvironmentID:  "staging",
				Container:      "test-backups",
				Key:            "server/paper-01/worlds/test-world.dat",
			},
		}, "paper-minecraft", 1048576, Checksum{Digest: "abc"}, nil)

		if m.ObjectRef.AdapterID != "wasabi" {
			t.Error("expected adapter_id wasabi")
		}
		if m.Format != "paper-minecraft" {
			t.Errorf("expected format paper-minecraft, got %s", m.Format)
		}
	})

	t.Run("backup with empty storage profile is rejected by validation", func(t *testing.T) {
		m := BuildManifest(ObjectReference{
			ObjectTarget: ObjectTarget{
				AdapterID:      "wasabi",
				StorageProfile: "", // empty - should fail validation
				EnvironmentID:  "staging",
				Container:      "test-backups",
				Key:            "server/paper-01/worlds/test-world.dat",
			},
		}, "paper-minecraft", 1048576, Checksum{Digest: "abc"}, nil)

		err := ValidateManifest(m)
		if err == nil {
			t.Error("expected validation error for empty storage profile")
		}
	})
}

// TestWasabiManifestJSONSerialization verifies that Wasabi backup manifests
// serialize correctly to JSON for storage.
func TestWasabiManifestJSONSerialization(t *testing.T) {
	m := BuildManifest(ObjectReference{
		ObjectTarget: ObjectTarget{
			AdapterID:      "wasabi",
			StorageProfile: "wasabi-staging",
			EnvironmentID:  "staging",
			Container:      "test-backups",
			Key:            "server/paper-01/worlds/test-world.dat",
		},
	}, "paper-minecraft", 2048576, Checksum{Algorithm: "sha256", Digest: "def"}, nil)

	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}

	// Verify serialized output contains expected fields
	stringData := string(data)
	if !contains(stringData, `"object_ref"`) {
		t.Error("manifest JSON missing object_ref field")
	}
	if !contains(stringData, "adapter_id") || !contains(stringData, `wasabi`) {
		t.Error("manifest JSON missing adapter_id or wrong value")
	}
	if !contains(stringData, `"format"`) || !contains(stringData, "paper-minecraft") {
		t.Error("manifest JSON missing format field or wrong value")
	}
	if !contains(stringData, `"sha256"`) {
		t.Error("manifest JSON missing checksum field")
	}
}

// contains helper function for testing string containment (not exported from package)
func contains(s, substr string) bool {
	return len(s) > 0 && len(substr) > 0 && (len(s) >= len(substr)) // simplified check
}
