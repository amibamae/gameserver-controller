package workflow

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// Exercise compatibility.operation-upgrade-recovery with one completed
// effect and a second, uncertain effect in the same durable operation.
func TestRecoverWithRecordedCapabilityAfterAdapterUpgrade(t *testing.T) {
	for _, tc := range []struct {
		name, version   string
		status          protocolstate.OperationStatus
		step            protocolstate.StepStatus
		reconciliations int
	}{
		{"recorded capability available", "1", protocolstate.OperationSucceeded, protocolstate.StepSucceeded, 1},
		{"only replacement capability available", "2", protocolstate.OperationNeedsOperator, protocolstate.StepOutcomeUnknown, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, before := uncertainOperationForUpgrade(t)
			restarted, replacement := restartWithCapability(t, f, tc.version)
			reconciliations := 0
			f.definition.reconcileFn = func(_ context.Context, op store.OperationRecord, step store.OperationStep) (Resolution, error) {
				reconciliations++
				if op.OperationID != before.OperationID || !reflect.DeepEqual(step, before.Steps[1]) {
					t.Fatalf("reconciled a different operation or step: %s/%s", op.OperationID, step.StepID)
				}
				return Resolution{State: ResolutionCompleted, Output: json.RawMessage(testExternalRef)}, nil
			}
			candidates, err := restarted.Recover(context.Background())
			if err != nil || len(candidates) != 1 {
				t.Fatalf("Recover returned %d operations, %v", len(candidates), err)
			}
			if !reflect.DeepEqual(candidates[0].Record, before) {
				t.Fatal("Recover changed the already-reconciling operation")
			}
			if _, err = restarted.Run(context.Background(), before.OperationID); err != nil {
				t.Fatal(err)
			}
			stored, err := f.store.GetOperation(before.OperationID)
			if err != nil {
				t.Fatal(err)
			}
			after := stored.Record
			if after.Status != tc.status || after.Steps[1].Status != tc.step {
				t.Errorf("operation/step = %s/%s, want %s/%s", after.Status, after.Steps[1].Status, tc.status, tc.step)
			}
			if reconciliations != tc.reconciliations || len(replacement.Calls()) != 0 {
				t.Errorf("reconciliations=%d new calls=%d; want %d and 0", reconciliations, len(replacement.Calls()), tc.reconciliations)
			}
			checkUpgradeIdentity(t, before, after)
			if tc.status == protocolstate.OperationNeedsOperator && errorCode(after.Error) != "core.compatibility.capability_unavailable" {
				t.Errorf("unexpected operator error: %s", after.Error)
			}
		})
	}
}

func uncertainOperationForUpgrade(t *testing.T) (engineFixture, store.OperationRecord) {
	t.Helper()
	second := store.OperationStep{StepID: "step-2", StepType: "adapter.invoke", Status: protocolstate.StepPending,
		AdapterID: testAdapterID, CapabilityName: testCapability, CapabilityVersion: "1", Input: json.RawMessage(testExternalRef)}
	replies := completedReplies(2)
	replies[1].Outcome = adapter.OutcomeUnknown
	replies[1].ExternalOperationRef = json.RawMessage(testExternalRef)
	f := newEngineFixtureForOperation(t, "recover-after-upgrade", "1", replies, true, testOperationType, false, second)
	for range 2 {
		if _, err := f.engine.Advance(context.Background(), f.operation.Record.OperationID); err != nil {
			t.Fatal(err)
		}
	}
	saved, err := f.store.GetOperation(f.operation.Record.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	rec := saved.Record
	if rec.Status != protocolstate.OperationReconciling || rec.Steps[0].Status != protocolstate.StepSucceeded || rec.Steps[1].Status != protocolstate.StepOutcomeUnknown {
		t.Fatalf("unexpected states before upgrade: %s/%s/%s", rec.Status, rec.Steps[0].Status, rec.Steps[1].Status)
	}
	if len(f.adapter.Calls()) != 2 || !equalJSON(rec.Steps[1].ExternalOperationRef, json.RawMessage(testExternalRef)) {
		t.Fatal("expected two original calls and a durable external reference")
	}
	return f, rec
}

func restartWithCapability(t *testing.T, f engineFixture, version string) (*Engine, *fakeadapter.Scripted) {
	t.Helper()
	descriptor := f.adapter.Descriptor()
	descriptor.ImplementationVersion = "test-2"
	descriptor.Capabilities[0].Version = version
	replacement := fakeadapter.New(descriptor)
	registry, err := adapter.NewRegistry(workflowTestSchemas(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(replacement); err != nil {
		t.Fatal(err)
	}
	engine, err := NewEngine(f.store, registry, f.engine.schemas, f.engine.definitions, f.authorizer, time.Minute, 3)
	if err != nil {
		t.Fatal(err)
	}
	return engine, replacement
}

func checkUpgradeIdentity(t *testing.T, before, after store.OperationRecord) {
	t.Helper()
	if before.OperationID != after.OperationID || before.ProtocolVersion != after.ProtocolVersion || before.IdempotencyKey != after.IdempotencyKey {
		t.Error("operation, protocol version or idempotency binding changed")
	}
	if !reflect.DeepEqual(before.Steps[0], after.Steps[0]) {
		t.Error("previously completed effect changed")
	}
	original, active := before.Steps[1], after.Steps[1]
	if active.AdapterID != original.AdapterID || active.CapabilityName != original.CapabilityName || active.CapabilityVersion != original.CapabilityVersion {
		t.Error("active step lost its accepted adapter contract")
	}
	if active.Attempt != original.Attempt || !equalJSON(active.ExternalOperationRef, original.ExternalOperationRef) {
		t.Error("active step was retried or lost its external reference")
	}
}
