package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// earlierStart is the start workflow of a controller that sent the first unit
// start without asking for runtime identity. Its later attempts are checked by
// the current workflow.
type earlierStart struct{ *ServerStartWorkflow }

func (w earlierStart) CheckPreconditions(ctx context.Context, operation store.OperationRecord, step store.OperationStep) error {
	if step.StepID == startRuntimeStep && step.Attempt == 0 {
		return nil
	}
	return w.ServerStartWorkflow.CheckPreconditions(ctx, operation, step)
}

// newSentVersionOneStart accepts a version 1 start plan whose first start is
// sent with an unknown outcome, while the unit stays stopped.
func newSentVersionOneStart(t *testing.T) (serverStartFixture, string) {
	t.Helper()
	// The fixture's own start ends before the unit start and frees the server.
	f := newServerStartFixture(t, true, adapter.OutcomeUnknown, "stopped")
	first, err := f.engine.Run(t.Context(), f.operation.Record.OperationID)
	if err != nil || first.Record.Status != protocolstate.OperationFailed {
		t.Fatalf("first start = %s, %v; want it refused", first.Record.Status, err)
	}
	now := time.Now().UTC()
	script := func(fake *fakeadapter.Scripted, capability, output string) {
		reply := fakeadapter.Reply{Outcome: adapter.OutcomeCompleted, Output: json.RawMessage(output), ObservedAt: now}
		if err := fake.SetScript(capability, reply); err != nil {
			t.Fatal(err)
		}
	}
	script(f.hosting, "hosting.instance.inspect", fmt.Sprintf(`{"instance_ref":%s,"state":"active","observed_at":%q}`, startTestInstance, now.Format(time.RFC3339Nano)))
	script(f.execution, "execution.unit.inspect", fmt.Sprintf(`{"unit_ref":%s,"state":"stopped","observed_at":%q}`, startTestUnit, now.Format(time.RFC3339Nano)))

	const id = "start-version-one"
	planned := f.operation.Record
	next := store.OperationRecord{OperationID: id, OperationType: planned.OperationType, ProtocolVersion: planned.ProtocolVersion, Target: planned.Target,
		ActorID: planned.ActorID, IdempotencyKey: id, RequestFingerprint: planned.RequestFingerprint, RequestSnapshot: planned.RequestSnapshot}
	if next.Steps, err = f.workflow.BuildPlan(t.Context(), next); err != nil {
		t.Fatal(err)
	}
	planVersionOne(next.Steps)
	if _, _, err := f.store.AcceptOperation(next, testProof(18), []string{store.LogicalServerLockScope(startTestEnvID, startTestServerID)}); err != nil {
		t.Fatal(err)
	}
	old := oldRuntimeIdentity{adapterRuntime: f.registry, capabilities: runtimeIdentityCapabilities}
	f.workflow.adapters, f.engine.adapters = old, old
	definitions := NewDefinitions()
	if err := definitions.Register("server.start", earlierStart{f.workflow}); err != nil {
		t.Fatal(err)
	}
	f.engine.definitions = definitions
	return f, id
}

// TestRefusedStartRetryReportsTheStartThatWasSent pins that a start which was
// sent, proven not to have taken effect and then refused ends the operation
// and says that one start was sent.
func TestRefusedStartRetryReportsTheStartThatWasSent(t *testing.T) {
	f, id := newSentVersionOneStart(t)
	ended, err := f.engine.Run(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	server, err := f.store.GetLogicalServer(startTestEnvID, startTestServerID)
	if err != nil {
		t.Fatal(err)
	}
	step := operationStep(ended.Record, startRuntimeStep)
	_, lockErr := f.store.GetResourceLock(store.LogicalServerLockScope(startTestEnvID, startTestServerID))
	got := fmt.Sprintf("operation %s, step %s after %d attempts, server %s, lock %v, partial %v",
		ended.Record.Status, step.Status, step.Attempt, server.Record.LifecycleState, lockErr, decodeObject(ended.Record.Result)["partial"])
	const want = "operation failed, step failed after 1 attempts, server failed, lock operation not found, partial true"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	refusal := protocolError("core.safety.precondition_unmet", "safety_blocked",
		"The selected execution or game capability does not report runtime identity; the earlier runtime start did not take effect and no further start was issued.",
		id, false, "inspect_operation", false)
	if !equalJSON(ended.Record.Error, refusal) || !equalJSON(step.Error, refusal) {
		t.Errorf("operation error %s, step error %s; want %s", ended.Record.Error, step.Error, refusal)
	}
	starts := 0
	for _, call := range f.execution.Calls() {
		if call.Params.Capability == "execution.unit.start" {
			starts++
		}
	}
	if starts != 1 {
		t.Errorf("the unit start was sent %d times, want once", starts)
	}
}

// TestStartRefusalNamesTheStartsSoFar pins both reasons for refusing a unit
// start, before and after one was sent.
func TestStartRefusalNamesTheStartsSoFar(t *testing.T) {
	for reason, change := range map[string]func(*store.OperationRecord){
		"The selected execution or game capability does not report runtime identity": func(operation *store.OperationRecord) { planVersionOne(operation.Steps) },
		"The exact provider instance is not active":                                  startStopR3OpStep(startInspectInstanceStep, startStopR3Output(startStopR3InstanceOutput(startTestInstance, "stopped"))),
	} {
		for _, sent := range []struct {
			attempts int
			status   protocolstate.StepStatus
			ending   string
		}{
			{0, protocolstate.StepPending, "; no runtime start was issued."},
			{1, protocolstate.StepOutcomeUnknown, "; the earlier runtime start did not take effect and no further start was issued."},
			{2, protocolstate.StepWaiting, "; the earlier runtime start did not take effect and no further start was issued."},
		} {
			f := newStartStopR3Fixture(t)
			operation := startStopR3PlannedStart(t, f)
			change(&operation)
			start := operationStep(operation, startRuntimeStep)
			start.Attempt, start.Status = sent.attempts, sent.status
			refused, err := f.start.HandlePreconditionFailure(t.Context(), operation, start, nil)
			if message := stepFieldString(refused.Error, "message"); err != nil || message != reason+sent.ending {
				t.Errorf("%s after %d attempts = %q, %v; want %q", sent.status, sent.attempts, message, err, reason+sent.ending)
			}
		}
	}
}
