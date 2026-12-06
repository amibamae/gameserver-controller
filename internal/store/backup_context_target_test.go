package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	bolt "go.etcd.io/bbolt"
)

const backupContextVM = `{"adapter_id":"hosting.fake","environment_id":"staging","resource_kind":"instance","external_id":"vm-1"}`

// acceptedBackupWithoutInstance rewrites the fixture's accepted backup the
// way the management API submits one: the target names the server and
// environment only, and the trusted plan carries the inspected instance.
func acceptedBackupWithoutInstance(t *testing.T, steps []OperationStep) (*BoltStore, StoredOperation) {
	t.Helper()
	s, op := backupContextFixture(t)
	op.Record.Target.InstanceRef = nil
	op.Record.Steps = steps
	encoded, err := json.Marshal(operationEnvelope{Record: op.Record, Revision: op.Revision})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(operationsBucket).Put([]byte(op.Record.OperationID), encoded)
	}); err != nil {
		t.Fatal(err)
	}
	return s, op
}

func backupInspectStep(instance string) OperationStep {
	return backupAdapterStep("inspect-instance", "hosting.instance.inspect", `{"instance_ref":`+instance+`}`)
}

func backupAdapterStep(id, capability, input string) OperationStep {
	return OperationStep{StepID: id, StepType: "adapter.invoke", CapabilityName: capability, CapabilityVersion: "1",
		AdapterID: "fake", Status: protocolstate.StepPending, Input: json.RawMessage(input)}
}

func TestBackupCaptureBindsThePlannedInstance(t *testing.T) {
	s, op := acceptedBackupWithoutInstance(t, []OperationStep{backupInspectStep(backupContextVM)})
	captured, err := s.CaptureBackupInitialState(op.Record.OperationID, op.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if captured.Record.BackupInitialLifecycleState != protocolstate.ServerStopped {
		t.Fatalf("captured state = %q", captured.Record.BackupInitialLifecycleState)
	}
	if !bytes.Equal(captured.Record.Target.InstanceRef, []byte(backupContextVM)) {
		t.Fatalf("captured target instance = %s", captured.Record.Target.InstanceRef)
	}
	stored, err := s.GetOperation(op.Record.OperationID)
	if err != nil || !bytes.Equal(stored.Record.Target.InstanceRef, []byte(backupContextVM)) {
		t.Fatalf("durable target instance = %s, %v", stored.Record.Target.InstanceRef, err)
	}
	next := stored.Record
	next.Target.InstanceRef = json.RawMessage(`{"adapter_id":"hosting.fake","environment_id":"staging","resource_kind":"instance","external_id":"other"}`)
	if _, err := s.UpdateOperation(stored.Revision, next); !errors.Is(err, ErrImmutableFields) {
		t.Fatalf("rebinding the captured instance returned %v", err)
	}
}

func TestBackupCaptureRefusesAnUnboundOrMovedPlannedInstance(t *testing.T) {
	other := `{"adapter_id":"hosting.fake","environment_id":"staging","resource_kind":"instance","external_id":"replacement"}`
	for _, tc := range []struct {
		name  string
		steps []OperationStep
	}{
		{"server holds another instance", []OperationStep{backupInspectStep(other)}},
		{"no instance inspection", []OperationStep{backupAdapterStep("inspect-runtime", "execution.unit.inspect", `{}`)}},
		{"instance is not an object", []OperationStep{backupInspectStep(`"vm-1"`)}},
		{"not an instance", []OperationStep{backupInspectStep(`{"adapter_id":"hosting.fake","environment_id":"staging","resource_kind":"volume","external_id":"vm-1"}`)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, op := acceptedBackupWithoutInstance(t, tc.steps)
			if _, err := s.CaptureBackupInitialState(op.Record.OperationID, op.Revision); !errors.Is(err, ErrLogicalServerTargetMismatch) {
				t.Fatalf("capture error = %v, want ErrLogicalServerTargetMismatch", err)
			}
			stored, err := s.GetOperation(op.Record.OperationID)
			if err != nil || stored.Record.BackupInitialLifecycleState != "" || len(stored.Record.Target.InstanceRef) != 0 {
				t.Fatalf("refused capture changed the operation: %+v, %v", stored.Record, err)
			}
		})
	}
}
