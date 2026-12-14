package workflow

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

type backupRefusalCase struct {
	name     string
	stepID   string
	change   func(*testing.T, *store.OperationRecord)
	message  string // empty when the operation must wait for an operator
	category string
	operator bool
}

// Each stored rejection fails the backup with its own message, which
// releases the server lock. Anything unproven waits for an operator.
func TestBackupPreconditionFailureReportsTheStoredRejection(t *testing.T) {
	readback := backupDataStepID("readback", "world")
	upload := backupDataStepID("upload", "world")
	capture := backupDataStepID("capture", "world")
	const blocked = "safety_blocked"
	runBackupRefusals(t, []backupRefusalCase{
		{name: "save rejected", stepID: backupStopRuntimeStep, change: backupR3Rejected(backupSaveGameStep),
			message: "The game adapter rejected the backup save; the runtime was not stopped.", category: blocked},
		{name: "preparation rejected", stepID: capture, change: backupR3Rejected(backupPrepareStep),
			message: `The game adapter rejected backup preparation for data set "world".`, category: blocked},
		{name: "capture rejected", stepID: upload, change: backupR3Rejected(capture),
			message: `The game adapter rejected capture of data set "world".`, category: blocked},
		{name: "not uploaded", stepID: readback, change: backupR3Field(upload, "upload_state", "not_uploaded"),
			message: `Storage confirmed that data set "world" was not uploaded.`, category: "provider_failure", operator: true},
		{name: "validation rejected", stepID: backupStartRuntimeStep, change: backupR3Rejected(backupValidateStep),
			message: "Game-specific backup validation did not confirm every required check.", category: blocked},
		{name: "confirmed save", stepID: backupStopRuntimeStep},
		{name: "preparation after a confirmed stop", stepID: backupPrepareStep},
		{name: "capture after a confirmed preparation", stepID: capture},
		{name: "upload after a confirmed capture", stepID: upload},
		{name: "readback after a confirmed upload", stepID: readback},
		{name: "start after a passed validation", stepID: backupStartRuntimeStep},
		{name: "readiness", stepID: backupReadinessStep},
	})
}

// A backup whose own inspection shows the instance or the game runtime not
// running has changed nothing, so it fails instead of holding the server lock.
func TestBackupPreconditionFailureReportsAStoppedTarget(t *testing.T) {
	const instanceDown = "The exact provider instance is not active; the backup changed nothing."
	const runtimeDown = "The exact execution unit was not confirmed running, so the game cannot save; the backup changed nothing."
	var cases []backupRefusalCase
	for state, message := range map[string]string{"creating": instanceDown, "stopped": instanceDown, "destroying": instanceDown,
		"destroyed": instanceDown, "failed": instanceDown, "active": "", "unknown": ""} {
		cases = append(cases, backupRefusalCase{name: "instance " + state, stepID: backupInspectRuntimeStep, message: message, category: "safety_blocked",
			change: backupR3Field(backupInspectInstanceStep, "state", state)})
	}
	for state, message := range map[string]string{"absent": runtimeDown, "stopped": runtimeDown, "failed": runtimeDown,
		"starting": runtimeDown, "stopping": runtimeDown, "unknown": runtimeDown, "running": ""} {
		cases = append(cases, backupRefusalCase{name: "runtime " + state, stepID: backupDescribeDataStep, message: message, category: "safety_blocked",
			change: backupR3Field(backupInspectRuntimeStep, "state", state)})
	}
	stoppedRuntime := func(change func(*testing.T, *store.OperationRecord)) func(*testing.T, *store.OperationRecord) {
		return func(t *testing.T, operation *store.OperationRecord) {
			setBackupOutputField(t, operation, backupInspectRuntimeStep, "state", "stopped")
			change(t, operation)
		}
	}
	otherRef := json.RawMessage(`{"adapter_id":"other","environment_id":"staging","resource_kind":"other","external_id":"other"}`)
	cases = append(cases,
		backupRefusalCase{name: "runtime of another unit", stepID: backupDescribeDataStep, change: stoppedRuntime(backupR3Field(backupInspectRuntimeStep, "unit_ref", otherRef))},
		backupRefusalCase{name: "runtime inspection unfinished", stepID: backupDescribeDataStep,
			change: stoppedRuntime(func(_ *testing.T, operation *store.OperationRecord) {
				backupR3Pending(operation, backupInspectRuntimeStep)
			})},
		backupRefusalCase{name: "stopped runtime of a stopped server", stepID: backupDescribeDataStep,
			change: stoppedRuntime(func(_ *testing.T, operation *store.OperationRecord) {
				operation.BackupInitialLifecycleState = protocolstate.ServerStopped
			})},
		backupRefusalCase{name: "stopped runtime of a degraded server", stepID: backupDescribeDataStep, message: runtimeDown, category: "safety_blocked",
			change: stoppedRuntime(func(_ *testing.T, operation *store.OperationRecord) {
				operation.BackupInitialLifecycleState = protocolstate.ServerDegraded
			})},
		backupRefusalCase{name: "another instance", stepID: backupInspectRuntimeStep, change: func(t *testing.T, operation *store.OperationRecord) {
			setBackupOutputField(t, operation, backupInspectInstanceStep, "state", "stopped")
			setBackupOutputField(t, operation, backupInspectInstanceStep, "instance_ref", otherRef)
		}},
	)
	runBackupRefusals(t, cases)
}

func runBackupRefusals(t *testing.T, cases []backupRefusalCase) {
	t.Helper()
	f := newBackupR3Fixture(t, true)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			operation := backupR3Copy(f.complete)
			if tc.change != nil {
				tc.change(t, &operation)
			}
			got, err := f.workflow.HandlePreconditionFailure(t.Context(), operation, operationStep(operation, tc.stepID), errors.New("unmet"))
			if err != nil || len(got.Output) != 0 || len(got.ExternalOperationRef) != 0 {
				t.Fatalf("HandlePreconditionFailure = %+v, %v", got, err)
			}
			if tc.message == "" {
				if got.State != ResolutionNeedsOperator || len(got.Error) != 0 {
					t.Fatalf("unproven refusal = %s %s, want needs_operator", got.State, got.Error)
				}
				return
			}
			want := protocolError("core.safety.backup_precondition_unmet", tc.category, tc.message, operation.OperationID, false, "inspect_operation", tc.operator)
			if got.State != ResolutionDefinitiveError || !equalJSON(got.Error, want) {
				t.Fatalf("refusal = %s %s, want %s", got.State, got.Error, want)
			}
		})
	}
}
