package controllerruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// The execution adapter applies the start but holds its reply. The restarted
// controller must inspect that exact unit and verify the new runtime's readiness.
func TestReferenceControllerRestartReconcilesStartedUnit(t *testing.T) {
	fixture := NewManagementReferenceFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()

	provisioned, generation := prepareStoppedServerForStartRecovery(t, ctx, fixture)
	before := fixture.OpenWithHeldStartReply(t)
	before.StartRunner(ctx, nil)
	started := acceptReferenceStartWithHeldReply(t, ctx, fixture, before)
	assertReferenceLock(t, before.Store, started.OperationID)
	if err := before.Close(); err != nil {
		t.Fatal(err)
	}

	after := fixture.Open(t, false)
	cleanupReferenceController(t, after)
	assertReferenceRecoveredStart(t, after, started)
	after.StartRunner(ctx, nil)
	completed := waitReferenceOperation(t, ctx, after, started.OperationID)
	ready := assertReferenceReady(t, after, completed)
	if want := startedGeneration(started.OperationID, generation); ready.DataGenerationID != want {
		t.Fatalf("recovered server generation = %q, want %q assigned once after %q", ready.DataGenerationID, want, generation)
	}
	assertReferenceUpgradeIdentity(t, started, completed)
	attempt := assertReferenceStepStatus(t, completed, "start-runtime", protocolstate.StepSucceeded)
	if attempt.Attempt != 1 || attempt.CapabilityVersion != referenceStep(t, started, "start-runtime").CapabilityVersion {
		t.Fatalf("start recovery changed the attempt or capability version: %+v", attempt)
	}
	assertReferenceRuntimeIncarnations(t, provisioned, completed)
	assertReferenceStartReconciled(t, fixture.f.dir)
}

// startedGeneration is the generation lifecycle section 6 requires once a
// stopped server starts again: a new one bound to the start operation.
func startedGeneration(operationID, stopped string) string {
	digest := sha256.Sum256([]byte("server.start\x00" + operationID + "\x00" + stopped))
	return "generation-" + hex.EncodeToString(digest[:16])
}

func prepareStoppedServerForStartRecovery(t *testing.T, ctx context.Context, fixture ManagementReferenceFixture) (store.OperationRecord, string) {
	t.Helper()
	controller := fixture.Open(t, false)
	cleanupReferenceController(t, controller)
	controller.StartRunner(ctx, nil)
	runReferenceOperation(t, ctx, controller, "server.define", referenceDefinition())
	provisioned := runReferenceOperation(t, ctx, controller, "server.provision", referenceProvisionRequest())
	assertReferenceReady(t, controller, provisioned)
	stopped := runReferenceOperation(t, ctx, controller, "server.stop", referenceDocument{"drain": false})
	server := assertReferenceResult(t, controller, stopped, protocolstate.ServerStopped)
	if err := controller.Close(); err != nil {
		t.Fatal(err)
	}
	return provisioned, server.DataGenerationID
}

func acceptReferenceStartWithHeldReply(t *testing.T, ctx context.Context, fixture ManagementReferenceFixture, controller *Runtime) store.OperationRecord {
	t.Helper()
	request := referenceDocument{"expected_instance_ref": referenceInstance()}
	accepted, replayed, err := acceptReferenceOperation(t, ctx, controller, "server.start", request)
	if err != nil || replayed {
		t.Fatalf("accept server.start = replayed %v, %v", replayed, err)
	}
	fixture.WaitForHeldStartReply(t, ctx)
	current, err := controller.Store.GetOperation(accepted.Record.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Record.Status != protocolstate.OperationRunning {
		t.Fatalf("interrupted start status = %q, want running", current.Record.Status)
	}
	start := assertReferenceStepStatus(t, current.Record, "start-runtime", protocolstate.StepRunning)
	if start.Attempt != 1 || len(start.Output) != 0 {
		t.Fatalf("interrupted start attempt = %d, output = %s, want first attempt without a reply", start.Attempt, start.Output)
	}
	return current.Record
}

func assertReferenceRecoveredStart(t *testing.T, controller *Runtime, started store.OperationRecord) {
	t.Helper()
	recovered, err := controller.Store.GetOperation(started.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if recovered.Record.Status != protocolstate.OperationReconciling {
		t.Fatalf("recovered start status = %q, want reconciling", recovered.Record.Status)
	}
	assertReferenceUpgradeIdentity(t, started, recovered.Record)
	step := assertReferenceStepStatus(t, recovered.Record, "start-runtime", protocolstate.StepOutcomeUnknown)
	if step.Attempt != 1 || len(step.Output) != 0 {
		t.Fatalf("recovered start attempt = %d, output = %s, want first attempt without a reply", step.Attempt, step.Output)
	}
	assertReferenceLock(t, controller.Store, started.OperationID)
	assertReferenceStepStatus(t, recovered.Record, "verify-runtime", protocolstate.StepPending)
	assertReferenceStepStatus(t, recovered.Record, "check-readiness", protocolstate.StepPending)
	server, err := controller.Store.GetLogicalServer(referenceEnvironment, referenceServer)
	if err != nil || server.Record.LifecycleState != protocolstate.ServerStarting {
		t.Fatalf("recovered server lifecycle = %q, %v; want starting before inspection", server.Record.LifecycleState, err)
	}
}

func assertReferenceStartReconciled(t *testing.T, directory string) {
	t.Helper()
	calls := assertReferenceCalls(t, directory, "execution", []string{
		"execution.unit.create", "execution.unit.start", "execution.unit.inspect",
		"execution.unit.inspect", "execution.unit.graceful_stop",
		"execution.unit.start", "execution.unit.inspect", "execution.unit.inspect",
	})
	var start referenceDocument
	if err := json.Unmarshal(calls[5].Input, &start); err != nil {
		t.Fatal(err)
	}
	for _, call := range calls[6:] {
		var inspect referenceDocument
		if err := json.Unmarshal(call.Input, &inspect); err != nil {
			t.Fatal(err)
		}
		if start["unit_ref"] == nil || !reflect.DeepEqual(inspect["unit_ref"], start["unit_ref"]) {
			t.Fatalf("start recovery inspected unit %v, want %v", inspect["unit_ref"], start["unit_ref"])
		}
	}
}
