package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestPublishedBackupInitialStateVector stores the operations of
// backup-initial-state-resume-policy.json: a succeeded backup without a known
// initial state is refused. The final-state rule is checked in
// internal/workflow (TestPublishedBackupFinalStateVectors).
func TestPublishedBackupInitialStateVector(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "protocol", "conformance", "test-vectors", "backup-initial-state-resume-policy.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vector struct {
		Input struct {
			Evaluations []struct {
				CaseID    string          `json:"case_id"`
				Operation OperationRecord `json:"operation"`
			} `json:"evaluations"`
		} `json:"input"`
	}
	if err := json.Unmarshal(raw, &vector); err != nil {
		t.Fatal(err)
	}
	refused := map[string]bool{"missing-initial-context": true, "unknown-initial-state": true}
	for _, test := range vector.Input.Evaluations {
		t.Run(test.CaseID, func(t *testing.T) {
			want := ""
			if refused[test.CaseID] {
				want = "invalid operation record: invalid backup_initial_lifecycle_state"
				delete(refused, test.CaseID)
			}
			got := ""
			if err := validateRecord(test.Operation); err != nil {
				got = err.Error()
			}
			if got != want {
				t.Fatalf("validateRecord error = %q; want %q", got, want)
			}
		})
	}
	if len(refused) != 0 {
		t.Fatalf("vector no longer has the cases %v", refused)
	}
}
