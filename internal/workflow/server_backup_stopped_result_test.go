package workflow

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const backupStoppedUnit = `{"adapter_id":"execution.fake","environment_id":"staging","resource_kind":"systemd-unit","external_id":"unit-1"}`

// TestStoppedBackupResultCarriesNoReadinessAssertion pins that a backup which
// leaves the server stopped is valid only with an exact final stopped
// inspection and without any readiness assertion.
func TestStoppedBackupResultCarriesNoReadinessAssertion(t *testing.T) {
	server := backupLifecycleServer(protocolstate.ServerStopped)
	operation := store.OperationRecord{
		OperationID: "backup-1", OperationType: "server.backup",
		Target: store.OperationTarget{ServerID: server.ServerID, EnvironmentID: server.EnvironmentID},
		Steps: []store.OperationStep{{
			StepID: backupVerifyStoppedStep, Status: protocolstate.StepSucceeded, Attempt: 1,
			Input:  json.RawMessage(`{"unit_ref":` + backupStoppedUnit + `}`),
			Output: json.RawMessage(`{"unit_ref":` + backupStoppedUnit + `,"state":"stopped","observed_at":"2026-11-07T09:00:00Z"}`),
		}},
	}
	schemas := acceptAllTestSchemas{version: "1.0.0"}
	for _, tc := range []struct {
		name      string
		readiness bool
		want      bool
	}{
		{name: "stopped without readiness", want: true},
		{name: "stopped with a readiness assertion", readiness: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			completed := operation
			completed.Result = backupStoppedResult(t, operation, server, tc.readiness)
			if got := hasValidBackupResult(completed, server, schemas, protocolstate.ServerStopped, time.Now().UTC()); got != tc.want {
				t.Fatalf("hasValidBackupResult = %v, want %v", got, tc.want)
			}
		})
	}
}

// backupStoppedResult turns the ready fixture into a stopped result, keeping
// its readiness assertion only when asked to.
func backupStoppedResult(t *testing.T, operation store.OperationRecord, server store.LogicalServer, readiness bool) json.RawMessage {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(backupReadyResult(operation, server), &payload); err != nil {
		t.Fatal(err)
	}
	data := payload["operation_data"].(map[string]any)
	data["final_lifecycle_state"] = string(protocolstate.ServerStopped)
	if !readiness {
		delete(data, "readiness_assertion")
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
