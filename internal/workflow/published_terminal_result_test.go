package workflow

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

func TestPublishedTypedLifecycleResultsUseEngineSuccessSchemas(t *testing.T) {
	var vector struct {
		Input map[string]store.OperationRecord `json:"input"`
	}
	loadPublishedResultVector(t, "typed-provision-backup-restore-destroy-results.json", &vector)
	schemas, err := loadWorkflowTestSchemas()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"provision_operation", "backup_operation", "restore_operation", "destroy_operation"} {
		t.Run(name, func(t *testing.T) {
			op, exists := vector.Input[name]
			if !exists || op.Status != protocolstate.OperationSucceeded {
				t.Fatal("published fixture is missing a completed operation")
			}
			if !validOperationResult(schemas, op, op.Result, true) {
				t.Fatal("engine success guard refused the published typed result")
			}
			withoutData := publishedResultWithoutOperationData(t, op.Result)
			if !validOperationResult(schemas, op, withoutData, false) {
				t.Fatal("the control result must still satisfy the generic result schema")
			}
			if validOperationResult(schemas, op, withoutData, true) {
				t.Fatal("engine success guard accepted a result without its required typed data")
			}
		})
	}
}

func TestPublishedFailedPartialResultsKeepTheirOperationType(t *testing.T) {
	var vector struct {
		Input struct {
			Operations []store.OperationRecord `json:"operations"`
		} `json:"input"`
		Expected struct {
			Evaluations []struct {
				ID              string `json:"operation_id"`
				PartialAccepted bool   `json:"partial_result_accepted"`
			} `json:"evaluations"`
		} `json:"expected"`
	}
	loadPublishedResultVector(t, "operation-type-binding.json", &vector)
	schemas, err := loadWorkflowTestSchemas()
	if err != nil {
		t.Fatal(err)
	}
	outcomes := make(map[string]bool, len(vector.Expected.Evaluations))
	for _, expected := range vector.Expected.Evaluations {
		outcomes[expected.ID] = expected.PartialAccepted
	}

	checked := 0
	for _, op := range vector.Input.Operations {
		// Cancellation has no running workflow in the 1.0 reference profile.
		if op.Status != protocolstate.OperationFailed {
			continue
		}
		checked++
		t.Run(op.OperationID, func(t *testing.T) {
			want, exists := outcomes[op.OperationID]
			if !exists {
				t.Fatal("published failed operation has no expected result")
			}
			if got := validOperationResult(schemas, op, op.Result, false); got != want {
				t.Fatalf("engine partial-result acceptance = %t, want %t", got, want)
			}
		})
	}
	if checked != 3 {
		t.Fatalf("checked %d failed results, want the three published cases", checked)
	}
}

func publishedResultWithoutOperationData(t *testing.T, raw json.RawMessage) json.RawMessage {
	t.Helper()
	var result map[string]json.RawMessage
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	if len(result["operation_data"]) == 0 {
		t.Fatal("published result contains no typed data to remove")
	}
	delete(result, "operation_data")
	out, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func loadPublishedResultVector(t *testing.T, name string, target any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "protocol", "conformance", "test-vectors", name))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, target); err != nil {
		t.Fatal(err)
	}
}
