package schemaregistry

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/inputbinding"
)

func TestOperationSchemaAndPlanAgreeOnBackupBindingLimit(t *testing.T) {
	const fullBackup = 1 + 4*64
	registry := loadRegistry(t)
	schema := "urn:gameserver-controller:" + registry.ProtocolVersion() + ":operations:operation"
	for _, count := range []int{fullBackup, fullBackup + 1} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			bindings := backupLimitBindings(count)
			steps := []inputbinding.Step{{StepID: "create-instance"}, {StepID: "prepare-host", Binding: bindings}}
			planErr := inputbinding.ValidatePlan(steps)
			schemaErr := registry.ValidateJSON(schema, backupLimitOperation(t, bindings))
			wantAccepted := count == fullBackup
			if (planErr == nil) != wantAccepted || (schemaErr == nil) != wantAccepted {
				t.Fatalf("accepted = %t, plan error = %v, schema error = %v", wantAccepted, planErr, schemaErr)
			}
		})
	}
}

func backupLimitBindings(count int) []inputbinding.Binding {
	bindings := make([]inputbinding.Binding, count)
	for index := range bindings {
		bindings[index] = inputbinding.Binding{
			TargetPointer: fmt.Sprintf("/manifest/objects/%d/object_ref", index),
			SourceStepID:  "create-instance",
			SourcePointer: "/instance_ref",
		}
	}
	return bindings
}

func backupLimitOperation(t *testing.T, bindings []inputbinding.Binding) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(examplesDir, "operation-accepted.json"))
	if err != nil {
		t.Fatal(err)
	}
	var operation map[string]any
	if err := json.Unmarshal(raw, &operation); err != nil {
		t.Fatal(err)
	}
	operation["steps"].([]any)[1].(map[string]any)["input_bindings"] = bindings
	result, err := json.Marshal(operation)
	if err != nil {
		t.Fatal(err)
	}
	return result
}
