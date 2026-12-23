package workflow

import (
	"encoding/json"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// Requirement (protocol/conformance/requirements.md, Operations): a backup's
// final state follows its captured initial state and resume_after_backup, and
// a restore's follows start_after_restore. Vectors:
// backup-initial-state-resume-policy.json,
// backup-result-no-resume-final-state.json and
// restore-result-final-state-policy.json.
//
// The published backups share one manifest that names another operation. The
// vectors judge only the final state, and this controller refuses a manifest
// of another operation, so each manifest is first given its own operation.
//
// The three degraded cases and ready-false of
// backup-initial-state-resume-policy.json record a different initial state
// than their name, so no case starts from degraded.
// TestDegradedBackupResumesOnlyOnExplicitRequestAndRequiresFreshReadiness
// covers that rule.

type publishedFinalStateCase struct {
	name      string
	operation store.OperationRecord
	accepted  bool
}

// publishedFinalStateCases loads every case of a vector with its published
// outcome.
func publishedFinalStateCases(t *testing.T, name string) []publishedFinalStateCase {
	t.Helper()
	var vector struct {
		Input struct {
			Evaluations []struct {
				CaseID    string                `json:"case_id"`
				Operation store.OperationRecord `json:"operation"`
			} `json:"evaluations"`
		} `json:"input"`
		Expected struct {
			Evaluations []struct {
				CaseID  string `json:"case_id"`
				Matches *bool  `json:"final_state_matches_policy"`
			} `json:"evaluations"`
		} `json:"expected"`
	}
	loadPublishedResultVector(t, name, &vector)
	inputs, expected := vector.Input.Evaluations, vector.Expected.Evaluations
	if len(inputs) == 0 || len(inputs) != len(expected) {
		t.Fatalf("%s has %d cases and %d outcomes", name, len(inputs), len(expected))
	}
	cases := make([]publishedFinalStateCase, len(inputs))
	for i, input := range inputs {
		if input.CaseID != expected[i].CaseID || expected[i].Matches == nil {
			t.Fatalf("%s case %q has no published outcome", name, input.CaseID)
		}
		cases[i] = publishedFinalStateCase{name: input.CaseID, operation: input.Operation, accepted: *expected[i].Matches}
	}
	return cases
}

// plannedBackupFinalState is the state the planning rule gives a backup.
func plannedBackupFinalState(t *testing.T, operation store.OperationRecord) protocolstate.ServerState {
	t.Helper()
	var parameters struct {
		ResumeAfterBackup *bool `json:"resume_after_backup"`
	}
	if err := json.Unmarshal(operation.RequestSnapshot.Parameters, &parameters); err != nil {
		t.Fatal(err)
	}
	if _, resume := backupResumePlan(operation.BackupInitialLifecycleState, parameters.ResumeAfterBackup); resume {
		return protocolstate.ServerReady
	}
	return protocolstate.ServerStopped
}

func TestPublishedBackupFinalStateVectors(t *testing.T) {
	for _, vector := range []string{"backup-initial-state-resume-policy.json", "backup-result-no-resume-final-state.json"} {
		for _, test := range publishedFinalStateCases(t, vector) {
			t.Run(test.name, func(t *testing.T) {
				backup := test.operation
				nameBackupAsController(t, &backup)
				backup.Result = restoreR3Patch(t, backup.Result, backup.OperationID, "operation_data", "manifest", "source_operation_id")
				planned := plannedBackupFinalState(t, backup)
				if got := hasValidBackupResult(backup, publishedResultServer(backup), workflowTestSchemas(t), planned, *backup.CompletedAt); got != test.accepted {
					t.Fatalf("result accepted = %v with planned final state %s; want %v", got, planned, test.accepted)
				}
			})
		}
	}
}

func TestPublishedRestoreFinalStateVector(t *testing.T) {
	for _, test := range publishedFinalStateCases(t, "restore-result-final-state-policy.json") {
		t.Run(test.name, func(t *testing.T) {
			restore := test.operation
			nameRestoreAsController(t, &restore)
			if got := hasValidRestoreResult(restore, publishedResultServer(restore), workflowTestSchemas(t), *restore.CompletedAt); got != test.accepted {
				t.Fatalf("result accepted = %v; want %v", got, test.accepted)
			}
		})
	}
}
