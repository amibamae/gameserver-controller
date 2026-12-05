package schemaregistry

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// typeBindingVector is the part of operation-type-binding.json this test
// reads: the published operations and, for each, whether it is schema-valid.
type typeBindingVector struct {
	Input struct {
		Operations []json.RawMessage `json:"operations"`
	} `json:"input"`
	Expected struct {
		Evaluations []struct {
			OperationID string `json:"operation_id"`
			SchemaValid bool   `json:"schema_valid"`
		} `json:"evaluations"`
	} `json:"expected"`
}

// Requirement L65: the operation, its request snapshot and every present
// result share operation_type, including partial results. The vector's
// result-type mismatch, missing result type and malformed cancellation are
// schema-invalid; this checks that the runtime registry, not only the
// reference evaluator, refuses exactly those.
func TestOperationTypeBindingVectorThroughRegistry(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "protocol", "conformance", "test-vectors", "operation-type-binding.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vector typeBindingVector
	if err := json.Unmarshal(data, &vector); err != nil {
		t.Fatal(err)
	}
	if len(vector.Input.Operations) != 6 || len(vector.Input.Operations) != len(vector.Expected.Evaluations) {
		t.Fatalf("vector has %d operations and %d evaluations, want 6 of each", len(vector.Input.Operations), len(vector.Expected.Evaluations))
	}
	registry := loadRegistry(t)
	schemaID := "urn:gameserver-controller:" + registry.ProtocolVersion() + ":operations:operation"
	for i, operation := range vector.Input.Operations {
		want := vector.Expected.Evaluations[i]
		t.Run(want.OperationID, func(t *testing.T) {
			var identity struct {
				OperationID string `json:"operation_id"`
			}
			if err := json.Unmarshal(operation, &identity); err != nil || identity.OperationID != want.OperationID {
				t.Fatalf("operation %d is %q, evaluation names %q", i, identity.OperationID, want.OperationID)
			}
			err := registry.ValidateJSON(schemaID, operation)
			if (err == nil) != want.SchemaValid {
				t.Fatalf("registry validation error = %v, want schema_valid %v", err, want.SchemaValid)
			}
		})
	}
}
