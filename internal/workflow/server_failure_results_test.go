package workflow

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// Audit C17 (requirements L65, L76): a failed provision, backup or restore
// keeps its partial effects visible. Each builder's exact failure result is
// pinned here, including the operation type, completed and failed steps,
// affected resources and the partial flag, and every result must pass the
// generic operation-result schema the engine checks before storing it.

const failureResultInstance = `{"adapter_id":"hosting.fake","environment_id":"staging","external_id":"vm-1","resource_kind":"instance"}`

// failureResultError is a schema-valid protocol error; the engine stores a
// failure result only when the whole document passes the schema.
const failureResultError = `{"category":"provider_failure","code":"core.provider.failed","message":"synthetic step failure","retryable":false}`

func failedStepJSON(stepID, stepType string) string {
	return `{"error":` + failureResultError + `,"step_id":"` + stepID + `","step_type":"` + stepType + `"}`
}

type failureResultBuilder func(context.Context, store.OperationRecord, store.OperationStep, json.RawMessage) (json.RawMessage, error)

// requireFailureResult checks the exact bytes and the schema the engine uses.
func requireFailureResult(t *testing.T, build failureResultBuilder, operation store.OperationRecord, step store.OperationStep, want startStopR3FailureShape) {
	t.Helper()
	got, err := build(context.Background(), operation, step, json.RawMessage(failureResultError))
	startStopR3ExpectResult(t, got, err, want.json())
	schemas := workflowTestSchemas(t)
	if !validOperationResult(schemas, operation, got, false) {
		schemaID := "urn:gameserver-controller:" + schemas.ProtocolVersion() + ":operations:operation-result"
		t.Fatalf("failure result does not pass the operation-result schema the engine checks: %v", schemas.ValidateJSON(schemaID, got))
	}
}

// failStep marks stepID failed after the given number of dispatch attempts
// and returns it.
func failStep(operation *store.OperationRecord, stepID string, attempts int) store.OperationStep {
	for i := range operation.Steps {
		if operation.Steps[i].StepID == stepID {
			operation.Steps[i].Status = protocolstate.StepFailed
			operation.Steps[i].Attempt = attempts
			return operation.Steps[i]
		}
	}
	return store.OperationStep{}
}

// succeedStep marks stepID succeeded after one attempt with output.
func succeedStep(t *testing.T, operation *store.OperationRecord, stepID, output string) {
	t.Helper()
	for i := range operation.Steps {
		if operation.Steps[i].StepID == stepID {
			operation.Steps[i].Status = protocolstate.StepSucceeded
			operation.Steps[i].Attempt = 1
			operation.Steps[i].Output = json.RawMessage(output)
			return
		}
	}
	t.Fatalf("plan has no step %q", stepID)
}

func provisionFailureFixture(t *testing.T) (*ServerProvisionWorkflow, store.OperationRecord) {
	t.Helper()
	f := newProvisionPlanFixture(t)
	steps, err := f.workflow.BuildPlan(context.Background(), f.operation)
	if err != nil {
		t.Fatal(err)
	}
	operation := f.operation
	operation.Steps = steps
	return f.workflow, operation
}

func TestServerProvisionFailureResults(t *testing.T) {
	base := startStopR3FailureShape{operationType: "server.provision",
		summary: "Server provisioning did not satisfy all runtime and readiness postconditions."}
	created := `{"instance_ref":` + failureResultInstance + `}`

	t.Run("create refused before dispatch", func(t *testing.T) {
		workflow, operation := provisionFailureFixture(t)
		step := failStep(&operation, provisionCreateStep, 0)
		want := base
		want.failed = failedStepJSON("create-instance", "hosting.instance.create")
		requireFailureResult(t, workflow.BuildFailureResult, operation, step, want)
	})
	t.Run("readiness failed after the instance was created", func(t *testing.T) {
		workflow, operation := provisionFailureFixture(t)
		succeedStep(t, &operation, provisionCreateStep, created)
		step := failStep(&operation, provisionReadinessStep, 1)
		want := base
		want.affected, want.partial = failureResultInstance, true
		want.completed = `{"step_id":"create-instance","step_type":"hosting.instance.create"}`
		want.failed = failedStepJSON("check-readiness", "game.readiness.check")
		requireFailureResult(t, workflow.BuildFailureResult, operation, step, want)
	})
	t.Run("postconditions unmet after every step", func(t *testing.T) {
		workflow, operation := provisionFailureFixture(t)
		succeedStep(t, &operation, provisionCreateStep, created)
		want := base
		want.affected, want.partial = failureResultInstance, true
		want.completed = `{"step_id":"create-instance","step_type":"hosting.instance.create"}`
		want.unresolved = `{"condition_id":"server.provision.postcondition_unmet","description":"The workflow did not prove every exact provisioning and readiness postcondition."}`
		requireFailureResult(t, workflow.BuildFailureResult, operation, store.OperationStep{}, want)
	})
	// A create output that is not bound to the expected adapter is not listed
	// as an affected resource, but the dispatched create still marks the
	// result partial.
	t.Run("create output bound to another adapter", func(t *testing.T) {
		workflow, operation := provisionFailureFixture(t)
		succeedStep(t, &operation, provisionCreateStep, `{"instance_ref":{"adapter_id":"hosting.other","environment_id":"staging","external_id":"vm-1","resource_kind":"instance"}}`)
		step := failStep(&operation, provisionWaitStep, 1)
		want := base
		want.partial = true
		want.completed = `{"step_id":"create-instance","step_type":"hosting.instance.create"}`
		want.failed = failedStepJSON("wait-instance-active", "hosting.instance.wait")
		requireFailureResult(t, workflow.BuildFailureResult, operation, step, want)
	})
}

func backupFailureFixture(t *testing.T) (*ServerBackupWorkflow, store.OperationRecord) {
	t.Helper()
	workflow, operation := newBackupPlanFixture(t, false)
	steps, err := workflow.BuildPlan(context.Background(), operation)
	if err != nil {
		t.Fatal(err)
	}
	operation.Steps = steps
	return workflow, operation
}

func TestServerBackupFailureResults(t *testing.T) {
	base := startStopR3FailureShape{operationType: "server.backup",
		summary: "Server backup did not establish a complete, verified backup result."}

	t.Run("refused before any mutating step", func(t *testing.T) {
		workflow, operation := backupFailureFixture(t)
		succeedStep(t, &operation, backupInspectInstanceStep, `{}`)
		step := failStep(&operation, backupInspectRuntimeStep, 1)
		want := base
		want.affected = string(operation.Target.InstanceRef)
		want.completed = `{"step_id":"inspect-instance","step_type":"hosting.instance.inspect"}`
		want.failed = failedStepJSON("inspect-runtime", "execution.unit.inspect")
		requireFailureResult(t, workflow.BuildFailureResult, operation, step, want)
	})
	t.Run("save dispatched then stop refused before dispatch", func(t *testing.T) {
		workflow, operation := backupFailureFixture(t)
		succeedStep(t, &operation, backupSaveGameStep, `{}`)
		step := failStep(&operation, backupStopRuntimeStep, 0)
		want := base
		want.affected = string(operation.Target.InstanceRef)
		want.partial = true
		want.completed = `{"step_id":"save-game-data","step_type":"game.save.request"}`
		want.failed = failedStepJSON("stop-runtime", "execution.unit.graceful_stop")
		requireFailureResult(t, workflow.BuildFailureResult, operation, step, want)
	})
	t.Run("postconditions unmet", func(t *testing.T) {
		workflow, operation := backupFailureFixture(t)
		want := base
		want.affected = string(operation.Target.InstanceRef)
		want.unresolved = `{"condition_id":"server.backup.postcondition_unmet","description":"The operation did not establish exact capture, storage readback, and game-validation evidence."}`
		requireFailureResult(t, workflow.BuildFailureResult, operation, store.OperationStep{}, want)
	})
}

// restoreFailureFixture returns a planned restore. The fixture's target
// carries no instance_ref; instance, when set, is bound to the target.
func restoreFailureFixture(t *testing.T, instance string) (*ServerRestoreWorkflow, store.OperationRecord) {
	t.Helper()
	fixture := newPlannedRestoreR3Fixture(t, restoreR3ReplaceStart)
	operation := fixture.operation
	if instance != "" {
		operation.Target.InstanceRef = json.RawMessage(instance)
	}
	return fixture.workflow, operation
}

func TestServerRestoreFailureResults(t *testing.T) {
	base := startStopR3FailureShape{operationType: "server.restore",
		summary: "The selected backup was not proven restored to the exact target."}

	// With no instance_ref on the target, nothing is listed as affected.
	t.Run("compatibility refused before the restore was applied", func(t *testing.T) {
		workflow, operation := restoreFailureFixture(t, "")
		step := failStep(&operation, restoreCompatibilityStep, 1)
		want := base
		want.failed = failedStepJSON("check-restore-compatibility", "game.compatibility.check")
		requireFailureResult(t, workflow.BuildFailureResult, operation, step, want)
	})
	t.Run("restore applied then inspection failed", func(t *testing.T) {
		workflow, operation := restoreFailureFixture(t, failureResultInstance)
		succeedStep(t, &operation, restoreApplyStep, `{}`)
		step := failStep(&operation, restoreInspectStep, 1)
		want := base
		want.affected, want.partial = failureResultInstance, true
		want.completed = `{"step_id":"restore-backup","step_type":"game.restore"}`
		want.failed = failedStepJSON("inspect-restore", "game.restore.inspect")
		requireFailureResult(t, workflow.BuildFailureResult, operation, step, want)
	})
	t.Run("postconditions unmet", func(t *testing.T) {
		workflow, operation := restoreFailureFixture(t, failureResultInstance)
		want := base
		want.affected = failureResultInstance
		want.unresolved = `{"condition_id":"server.restore.postcondition_unmet","description":"The restore outcome or exact data-generation postconditions remain unresolved."}`
		requireFailureResult(t, workflow.BuildFailureResult, operation, store.OperationStep{}, want)
	})
}
