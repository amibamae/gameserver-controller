package controllerruntime

import (
	"encoding/json"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/store"
)

func TestBindDestroyTargetUsesTheExpectedInstance(t *testing.T) {
	instance := json.RawMessage(`{"adapter_id":"hosting.reference","environment_id":"staging","resource_kind":"instance","external_id":"vm-1"}`)
	other := json.RawMessage(`{"external_id":"vm-other"}`)
	request := func(operation string, target json.RawMessage, parameters string) store.OperationRecord {
		return store.OperationRecord{OperationType: operation, Target: store.OperationTarget{ServerID: "s", EnvironmentID: "e", InstanceRef: target},
			RequestSnapshot: store.RequestSnapshot{OperationType: operation, Parameters: json.RawMessage(parameters)}}
	}
	withExpected := `{"expected_instance_ref":` + string(instance) + `,"backup_profile":"storage"}`
	for _, tc := range []struct {
		name   string
		record store.OperationRecord
		want   json.RawMessage
	}{
		{"destroy binds the expected instance", request("server.destroy", nil, withExpected), instance},
		{"existing target is kept", request("server.destroy", other, withExpected), other},
		{"other operations are unchanged", request("server.backup", nil, withExpected), nil},
		{"malformed parameters leave no target", request("server.destroy", nil, `[]`), nil},
		{"missing expected instance leaves no target", request("server.destroy", nil, `{"backup_profile":"storage"}`), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := bindDestroyTarget(tc.record).Target.InstanceRef
			if string(got) != string(tc.want) {
				t.Fatalf("target instance = %s, want %s", got, tc.want)
			}
		})
	}
}
