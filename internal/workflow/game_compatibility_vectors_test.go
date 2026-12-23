package workflow

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// Requirement (protocol/conformance/requirements.md, Adapter): a
// compatibility result binds the exact backup and target release, holds one
// result per requested check, and unknown or incomplete evidence is never
// compatible. Vectors: game-compatibility-check-*.json.
//
// Each published request and result is recorded as a completed compatibility
// step and judged by the two checks that gate a restore: restoreCompatible for
// server.restore and provisionCompatibilitySucceeded for a server.provision
// that restores a backup.

type compatibilityVector struct {
	Input struct {
		Request json.RawMessage `json:"compatibility_input"`
		Result  json.RawMessage `json:"compatibility_output"`
	} `json:"input"`
	Expected struct {
		Accepted *bool `json:"compatibility_result_accepted"`
	} `json:"expected"`
}

// compatibilityRequest is the part of a published request that names the
// backup, the target release and the required checks.
type compatibilityRequest struct {
	Manifest struct {
		BackupID      string `json:"backup_id"`
		EnvironmentID string `json:"environment_id"`
	} `json:"source_manifest"`
	Release struct {
		GameAdapterID string `json:"game_adapter_id"`
		ReleaseID     string `json:"release_id"`
		GameVersion   string `json:"game_version"`
	} `json:"target_release"`
	Required []string `json:"required_check_ids"`
}

// decodePublishedVector reads one published conformance vector into target.
func decodePublishedVector(t *testing.T, name string, target any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "protocol", "conformance", "test-vectors", name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, target); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
}

func loadCompatibilityVector(t *testing.T, name string) compatibilityVector {
	t.Helper()
	var vector compatibilityVector
	decodePublishedVector(t, name, &vector)
	if vector.Expected.Accepted == nil {
		t.Fatalf("%s does not say whether the result is accepted", name)
	}
	return vector
}

// compatibilityVerdicts records result as the answer to request and returns
// what each restore gate decides about it.
func compatibilityVerdicts(t *testing.T, request, result json.RawMessage) map[string]bool {
	t.Helper()
	schemas := workflowTestSchemas(t)
	var asked compatibilityRequest
	if err := json.Unmarshal(request, &asked); err != nil {
		t.Fatal(err)
	}
	operation := func(stepID string) store.OperationRecord {
		return store.OperationRecord{
			Target: store.OperationTarget{EnvironmentID: asked.Manifest.EnvironmentID},
			Steps:  []store.OperationStep{{StepID: stepID, Status: protocolstate.StepSucceeded, Input: request, Output: result}},
		}
	}
	restore := ServerRestoreProfile{GameAdapterID: asked.Release.GameAdapterID, GameReleaseID: asked.Release.ReleaseID,
		GameVersion: asked.Release.GameVersion, RequiredCompatibilityCheckIDs: asked.Required}
	provision := ServerProvisionProfile{GameReleaseID: asked.Release.ReleaseID, RequiredCompatibilityCheckIDs: asked.Required}
	return map[string]bool{
		"server.restore":   restoreCompatible(operation(restoreCompatibilityStep), schemas, restore, asked.Manifest.BackupID, asked.Manifest.EnvironmentID),
		"server.provision": provisionCompatibilitySucceeded(operation(provisionCompatibilityStep), schemas, provision),
	}
}

func TestPublishedCompatibilityVectors(t *testing.T) {
	compatible := loadCompatibilityVector(t, "game-compatibility-check-compatible.json").Input.Result
	for _, name := range []string{
		"game-compatibility-check-compatible.json",
		"game-compatibility-check-incompatible.json",
		"game-compatibility-check-incomplete.json",
		"game-compatibility-check-migration-required.json",
		"game-compatibility-check-target-mismatch.json",
		"game-compatibility-check-unknown-reported-compatible.json",
		"game-compatibility-check-unknown.json",
	} {
		t.Run(name, func(t *testing.T) {
			vector := loadCompatibilityVector(t, name)
			for gate, accepted := range compatibilityVerdicts(t, vector.Input.Request, vector.Input.Result) {
				if accepted != *vector.Expected.Accepted {
					t.Errorf("%s accepted the published result = %v; want %v", gate, accepted, *vector.Expected.Accepted)
				}
			}
			// The same request with the compatible result is accepted, so a
			// refusal above comes from the published result alone.
			for gate, accepted := range compatibilityVerdicts(t, vector.Input.Request, compatible) {
				if !accepted {
					t.Errorf("%s refused the compatible result for this vector's request", gate)
				}
			}
		})
	}
}
