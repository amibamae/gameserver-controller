package workflow

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

// recoverHappyCallOrder is the only acceptable adapter call order: inspect,
// gate on health, drain before any mutation, save, restart, inspect the new
// runtime, check readiness, and only then re-register.
var recoverHappyCallOrder = []string{
	"hosting.instance.inspect",
	"game.health.check",
	"execution.unit.inspect",
	"integration.proxy.backend.drain",
	"game.save.request",
	"execution.unit.restart",
	"execution.unit.inspect",
	"game.readiness.check",
	"integration.proxy.backend.register",
}

func TestServerRecoverRestartsInPlaceWithExactCallOrder(t *testing.T) {
	f := newRecoverFixture(t)
	completed := f.run(t)
	if completed.Record.Status != protocolstate.OperationSucceeded {
		t.Fatalf("status = %s, error = %s", completed.Record.Status, completed.Record.Error)
	}
	if got := f.log.snapshot(); !reflect.DeepEqual(got, recoverHappyCallOrder) {
		t.Fatalf("call order = %v\nwant %v", got, recoverHappyCallOrder)
	}
	f.requireNoHostingMutation(t)
	if err := f.schemas.ValidateJSON("urn:gameserver-controller:"+f.schemas.ProtocolVersion()+":operations:server-recover-result", completed.Record.Result); err != nil {
		t.Fatalf("result is not a typed server.recover result: %v (%s)", err, completed.Record.Result)
	}
	server := f.server(t)
	if server.LifecycleState != protocolstate.ServerReady || !equalJSON(server.InstanceRef, json.RawMessage(startTestInstance)) {
		t.Fatalf("server = %s on %s, want ready on the same instance", server.LifecycleState, server.InstanceRef)
	}
	wantStates := []protocolstate.ServerState{
		protocolstate.ServerDraining, protocolstate.ServerStopping, protocolstate.ServerStopped,
		protocolstate.ServerStarting, protocolstate.ServerValidating, protocolstate.ServerReady,
	}
	events := server.LifecycleEvents[len(server.LifecycleEvents)-len(wantStates):]
	for i, event := range events {
		if event.ToState != wantStates[i] || event.OperationID != "recover-operation" {
			t.Fatalf("lifecycle event %d = %s by %s, want %s by recover-operation", i, event.ToState, event.OperationID, wantStates[i])
		}
	}
	requireRestartInputBound(t, f)
	requireRegisteredAssertionFresh(t, f)
	attempts, err := f.store.RecoveryAttempts(startTestEnvID, startTestServerID)
	if err != nil || len(attempts) != 1 || attempts[0].OperationID != "recover-operation" {
		t.Fatalf("recovery attempts = %#v, %v; want exactly this operation", attempts, err)
	}
}

// requireRestartInputBound checks the restart request the adapter received.
func requireRestartInputBound(t *testing.T, f *recoverFixture) {
	t.Helper()
	calls := f.execution.Calls()
	restart := calls[1]
	saveOutput := f.game.Calls()
	if restart.Params.Capability != "execution.unit.restart" || len(saveOutput) != 3 {
		t.Fatalf("execution/game calls = %d/%d", len(calls), len(saveOutput))
	}
	var input struct {
		UnitRef          json.RawMessage `json:"unit_ref"`
		ExpectedRuntime  string          `json:"expected_runtime_id"`
		SaveConfirmation json.RawMessage `json:"save_confirmation"`
		SaveStepID       string          `json:"save_step_id"`
		Force            bool            `json:"force"`
		Grace            int             `json:"grace_period_seconds"`
	}
	if err := json.Unmarshal(restart.Params.Input, &input); err != nil {
		t.Fatal(err)
	}
	stored := f.storedOperation(t)
	saveStep := operationStep(stored, recoverSaveStep)
	if input.ExpectedRuntime != recoverTestOldRuntime || input.SaveStepID != recoverSaveStep || input.Force || input.Grace != 60 {
		t.Fatalf("restart input = %s", restart.Params.Input)
	}
	if !equalJSON(input.SaveConfirmation, saveStep.Output) || !equalJSON(input.UnitRef, json.RawMessage(startTestUnit)) {
		t.Fatalf("restart save confirmation %s does not equal the recorded save output %s", input.SaveConfirmation, saveStep.Output)
	}
}

// requireRegisteredAssertionFresh checks that the registration carried the
// readiness observation of the new runtime.
func requireRegisteredAssertionFresh(t *testing.T, f *recoverFixture) {
	t.Helper()
	calls := f.proxy.Calls()
	register := calls[len(calls)-1]
	stored := f.storedOperation(t)
	readiness := operationStep(stored, recoverReadinessStep)
	assertion := stepField(register.Params.Input, "readiness_assertion")
	if !equalJSON(stepField(assertion, "observed_at"), stepField(readiness.Output, "observed_at")) ||
		string(stepField(readiness.Output, "runtime_id")) != `"`+recoverTestNewRuntime+`"` {
		t.Fatalf("registration assertion %s is not bound to readiness %s", assertion, readiness.Output)
	}
	if !equalJSON(stepField(assertion, "instance_ref"), json.RawMessage(startTestInstance)) {
		t.Fatalf("registration assertion instance = %s", stepField(assertion, "instance_ref"))
	}
}
