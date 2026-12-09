package workflow

import (
	"encoding/json"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/store"
)

const (
	backupPlannedInstance     = `{"adapter_id":"hosting.fake","environment_id":"staging","resource_kind":"instance","external_id":"vm-planned"}`
	backupReplacementInstance = `{"adapter_id":"hosting.fake","environment_id":"staging","resource_kind":"instance","external_id":"vm-replacement"}`
)

func backupAffectedInstanceOperation(target string, inspected string) store.OperationRecord {
	operation := store.OperationRecord{OperationType: "server.backup",
		Target: store.OperationTarget{EnvironmentID: "staging", ServerID: "srv-1"}}
	if target != "" {
		operation.Target.InstanceRef = json.RawMessage(target)
	}
	if inspected != "" {
		operation.Steps = []store.OperationStep{{StepID: backupInspectInstanceStep,
			CapabilityName: "hosting.instance.inspect", Input: json.RawMessage(`{"instance_ref":` + inspected + `}`)}}
	}
	return operation
}

// TestBackupFailureNamesThePlannedInstanceAfterAReplacement pins the
// failure result's affected instance to the accepted target, then the
// accepted plan, so a replacement made after acceptance is never reported as
// this backup's target. Only a plan without an inspection reads the server.
func TestBackupFailureNamesThePlannedInstanceAfterAReplacement(t *testing.T) {
	replaced := store.StoredLogicalServer{Record: store.LogicalServer{EnvironmentID: "staging", ServerID: "srv-1",
		InstanceRef: json.RawMessage(backupReplacementInstance)}}
	unreadable := &ServerBackupWorkflow{servers: testBackupServerRepository{}}
	workflow := &ServerBackupWorkflow{servers: testBackupServerRepository{record: replaced}}
	for _, tc := range []struct {
		name, target, inspected, want string
		workflow                      *ServerBackupWorkflow
	}{
		{"explicit target", backupPlannedInstance, backupReplacementInstance, backupPlannedInstance, workflow},
		{"planned inspection", "", backupPlannedInstance, backupPlannedInstance, workflow},
		{"no inspection reads the server", "", "", backupReplacementInstance, workflow},
		{"no inspection and no server store", "", "", "", nil},
		{"no inspection and an unreadable server", "", "", "", unreadable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.workflow.backupAffectedInstance(backupAffectedInstanceOperation(tc.target, tc.inspected))
			if string(got) != tc.want {
				t.Fatalf("affected instance = %s, want %s", got, tc.want)
			}
		})
	}
}
