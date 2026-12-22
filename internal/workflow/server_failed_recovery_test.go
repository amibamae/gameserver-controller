package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// A failed server leaves that state only through a new authorized operation
// (protocol/lifecycle.md). These tests reach failed through the engine and
// recover from it with a second operation of the same type.

// TestFailedDestroyIsFinishedByANewDestroy fails a destroy whose provider
// claimed success while the instance was still there. A new destroy with its
// own approval check moves the server from failed to destroying, sends one
// provider destroy, and frees the slot only after absence is confirmed.
func TestFailedDestroyIsFinishedByANewDestroy(t *testing.T) {
	fixture := newServerDestroyFixture(t)
	active := destroyInspection{state: "active"}
	scriptDestroyFault(t, fixture, completedDestroyReply(), active, active)
	runDestroyFixture(t, fixture)
	failed := destroyFaultState{Operation: protocolstate.OperationFailed, ErrorCode: "core.workflow.postcondition_unmet",
		DestroyCalls: 1, Lifecycle: protocolstate.ServerFailed, Capacity: store.CapacityDestroyOutcomeUnknown}
	if got := destroyFaultSnapshot(t, fixture); got != failed {
		t.Fatalf("first destroy:\n  got  %+v\n  want %+v", got, failed)
	}

	checks := fixture.authorizer.calls
	fixture.operation = acceptNextDestroy(t, fixture, "destroy-again")
	scriptDestroyFault(t, fixture, completedDestroyReply(), active, destroyInspection{state: "destroyed"})
	runDestroyFixture(t, fixture)
	finished := destroyFaultState{Operation: protocolstate.OperationSucceeded, DestroyCalls: 1,
		Lifecycle: protocolstate.ServerDestroyed, Capacity: store.CapacityDestroyed}
	if got := destroyFaultSnapshot(t, fixture); got != finished {
		t.Fatalf("second destroy:\n  got  %+v\n  want %+v", got, finished)
	}
	if got := fixture.authorizer.calls - checks; got != 2 {
		t.Fatalf("second destroy checked its approval %d times, want at planning and before the provider call", got)
	}
	requireOperationTransitions(t, fixture.base.store, "destroy-again", "failed->destroying", "destroying->destroyed")
}

func runDestroyFixture(t *testing.T, fixture serverDestroyFixture) {
	t.Helper()
	if _, err := fixture.engine.Run(context.Background(), fixture.operation.Record.OperationID); err != nil {
		t.Fatal(err)
	}
}

// acceptNextDestroy plans and accepts another destroy of the fixture's server.
func acceptNextDestroy(t *testing.T, fixture serverDestroyFixture, id string) store.StoredOperation {
	t.Helper()
	first := fixture.operation.Record
	next := store.OperationRecord{OperationID: id, OperationType: first.OperationType, ProtocolVersion: first.ProtocolVersion,
		Target: first.Target, ActorID: first.ActorID, IdempotencyKey: id + "-key",
		RequestFingerprint: "sha256:" + strings.Repeat("9", 64), RequestSnapshot: first.RequestSnapshot}
	steps, err := fixture.workflow.BuildPlan(context.Background(), next)
	if err != nil {
		t.Fatalf("plan a destroy of the failed server: %v", err)
	}
	next.Steps = steps
	accepted, _, err := fixture.base.store.AcceptOperation(next, testProof(49), []string{store.LogicalServerLockScope(startTestEnvID, startTestServerID)})
	if err != nil {
		t.Fatal(err)
	}
	return accepted
}

// TestFailedRestoreIsRepairedByANewRestore loses the reply of a restore whose
// exact execution the game then reports rejected. The overwrite had been
// dispatched, so the server is left failed with unknown data. A new restore
// moves it from failed to restoring and ends stopped on its own known
// generation.
func TestFailedRestoreIsRepairedByANewRestore(t *testing.T) {
	f := newRestorePlanTestFixture(t)
	operation, plan := f.defaultPlan(t)
	f.verifyBackupStream(t, operation, plan)

	failed := f.runRejectedRestore(t)
	if failed.Record.Status != protocolstate.OperationFailed || errorCode(failed.Record.Error) != "core.restore.rejected" {
		t.Fatalf("first restore = %s %s, want failed as rejected", failed.Record.Status, failed.Record.Error)
	}
	server := restoreTestLogicalServer(t, f)
	if server.LifecycleState != protocolstate.ServerFailed || server.DataGenerationStatus != "unknown" || server.DataGenerationID != "" {
		t.Fatalf("server after the failed restore = %s on %q (%s), want failed on unknown data",
			server.LifecycleState, server.DataGenerationID, server.DataGenerationStatus)
	}

	f.runStoppedRestore(t)
	requireOperationTransitions(t, f.operationStore, "restore-e2e", "failed->restoring", "restoring->stopped")
}

// runRejectedRestore runs a restore whose game.restore outcome is unknown and
// whose exact execution is then inspected as rejected.
func (f *restorePlanTestFixture) runRejectedRestore(t *testing.T) store.StoredOperation {
	t.Helper()
	operation := f.newOperation("restore-rejected", `{"backup_id":"backup-1","replace_existing_data":true,"approval_id":"approval-1"}`)
	operation.IdempotencyKey = "restore-rejected-key"
	operation.RequestFingerprint = "sha256:" + strings.Repeat("8", 64)
	operation.Target.InstanceRef = json.RawMessage(startTestInstance)
	steps, err := f.workflow.BuildPlan(context.Background(), operation)
	if err != nil {
		t.Fatal(err)
	}
	operation.Steps = steps
	if _, _, err := f.operationStore.AcceptOperation(operation, testProof(87), []string{store.LogicalServerLockScope(startTestEnvID, startTestServerID)}); err != nil {
		t.Fatal(err)
	}
	definitions := NewDefinitions()
	if err := definitions.Register("server.restore", f.workflow); err != nil {
		t.Fatal(err)
	}
	engine, err := NewEngine(f.operationStore, f.registry, f.schemas, definitions, &testResumeAuthorizer{}, time.Minute, 3)
	if err != nil {
		t.Fatal(err)
	}
	f.scriptRestore(t, operation)
	f.scriptRejectedRestore(t, operation)
	stored, err := engine.Run(context.Background(), operation.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

func (f *restorePlanTestFixture) scriptRejectedRestore(t *testing.T, operation store.OperationRecord) {
	t.Helper()
	at := time.Now().UTC()
	execution := json.RawMessage(`{"adapter_id":"game.paper","environment_id":"staging","resource_kind":"restore-execution","external_id":"restore-rejected"}`)
	output := func(outcome string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"backup_id":"backup-1","environment_id":"staging","source_data_generation_id":"generation-source","target":%s,"target_data_generation_id":"restore-restore-rejected","restore_execution_ref":%s,"outcome":%q,"observed_at":%q}`,
			stepField(operationStep(operation, restoreApplyStep).Input, "target"), execution, outcome, at.Format(time.RFC3339Nano)))
	}
	for capability, reply := range map[string]fakeadapter.Reply{
		"game.restore":         {Outcome: adapter.OutcomeUnknown, Output: output("outcome_unknown"), ExternalOperationRef: execution, ObservedAt: at},
		"game.restore.inspect": {Outcome: adapter.OutcomeCompleted, Output: output("rejected"), ObservedAt: at},
	} {
		if err := f.gameScript.SetScript(capability, reply); err != nil {
			t.Fatal(err)
		}
	}
}

// requireOperationTransitions checks every lifecycle transition the store
// recorded for one operation, in order.
func requireOperationTransitions(t *testing.T, operations *store.BoltStore, operationID string, want ...string) {
	t.Helper()
	server, err := operations.GetLogicalServer(startTestEnvID, startTestServerID)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, event := range server.Record.LifecycleEvents {
		if event.OperationID == operationID {
			got = append(got, string(event.FromState)+"->"+string(event.ToState))
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("transitions of %s = %v, want %v", operationID, got, want)
	}
}
