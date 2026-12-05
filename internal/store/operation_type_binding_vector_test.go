package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// Requirement L65. operation-define-snapshot-mismatch-001 is schema-valid,
// so only the store's record validation can refuse its request snapshot of
// another operation type. The two operations the vector accepts must pass.
// The vector's result-type mismatches are schema-invalid and are covered by
// schemaregistry's TestOperationTypeBindingVectorThroughRegistry.
func TestOperationTypeBindingVectorThroughRecordValidation(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "protocol", "conformance", "test-vectors", "operation-type-binding.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vector struct {
		Input struct {
			Operations []json.RawMessage `json:"operations"`
		} `json:"input"`
	}
	if err := json.Unmarshal(data, &vector); err != nil {
		t.Fatal(err)
	}
	records := make(map[string]OperationRecord, len(vector.Input.Operations))
	for _, operation := range vector.Input.Operations {
		var record OperationRecord
		if err := json.Unmarshal(operation, &record); err != nil {
			t.Fatalf("decode vector operation: %v", err)
		}
		records[record.OperationID] = record
	}
	want := map[string]string{
		"operation-provision-partial-001":         "<nil>",
		"operation-define-valid-cancellation-001": "<nil>",
		"operation-define-snapshot-mismatch-001":  "invalid operation record: invalid request_snapshot",
	}
	for operationID, message := range want {
		record, ok := records[operationID]
		if !ok {
			t.Fatalf("vector has no operation %q", operationID)
		}
		if got := errorString(validateRecord(record)); got != message {
			t.Errorf("validateRecord(%s) = %q, want %q", operationID, got, message)
		}
	}
}

func errorString(err error) string {
	if err == nil {
		return "<nil>"
	}
	return err.Error()
}
