package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// stopInspections are the read-only server.stop steps and their capabilities.
var stopInspections = []struct{ step, capability string }{
	{stopInspectInstanceStep, "hosting.instance.inspect"},
	{stopInspectUnitStep, "execution.unit.inspect"},
}

// stopTestEngine is a new controller process on operationStore.
func stopTestEngine(t *testing.T, f serverStopFixture, operationStore store.OperationStore, attempts int) *Engine {
	t.Helper()
	definitions := NewDefinitions()
	if err := definitions.Register("server.stop", f.workflow); err != nil {
		t.Fatal(err)
	}
	engine, err := NewEngine(operationStore, f.base.registry, f.base.schemas, definitions, &testResumeAuthorizer{}, time.Minute, attempts)
	if err != nil {
		t.Fatal(err)
	}
	return engine
}

// cutShortStop runs the stop until it calls capability, then ends the
// controller before the reply is recorded: by a crash, or by a normal stop
// that cancels the call. The call never reaches the scripted adapter.
func cutShortStop(t *testing.T, f serverStopFixture, capability string, crash bool, attempts int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	crashed := &atomic.Bool{}
	engine := stopTestEngine(t, f, &crashAfterRestartStore{BoltStore: f.base.store, crashed: crashed}, attempts)
	registry := engine.adapters
	engine.adapters = engineR5Adapters{registry, func(callCtx context.Context, adapterID string, request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
		if request.Params.Capability != capability {
			return registry.Invoke(callCtx, adapterID, request)
		}
		if crash {
			crashed.Store(true)
		} else {
			cancel()
		}
		return adapter.InvokeResponse{}, &adapter.InvocationError{Cause: context.Canceled}
	}}
	want := context.Canceled
	if crash {
		want = errSimulatedCrash
	}
	if _, err := engine.Run(ctx, f.operation.Record.OperationID); !errors.Is(err, want) {
		t.Fatalf("interrupted run error = %v, want %v", err, want)
	}
}

func requireStopServerState(t *testing.T, f serverStopFixture, want protocolstate.ServerState) {
	t.Helper()
	server, err := f.base.store.GetLogicalServer(startTestEnvID, startTestServerID)
	if err != nil || server.Record.LifecycleState != want {
		t.Fatalf("server state = %s, %v; want %s", server.Record.LifecycleState, err, want)
	}
}

func countStopCalls(f serverStopFixture, capability string) int {
	count := 0
	for _, fake := range []*fakeadapter.Scripted{f.base.hosting, f.base.execution, f.base.game} {
		for _, call := range fake.Calls() {
			if call.Params.Capability == capability {
				count++
			}
		}
	}
	return count
}

// TestServerStopRepeatsAnInspectionCutShort ends the controller during each
// inspection, by a crash and by a normal stop. The server stays ready, and the
// next controller repeats only that inspection, then saves and stops once.
func TestServerStopRepeatsAnInspectionCutShort(t *testing.T) {
	for _, read := range stopInspections {
		for name, crash := range map[string]bool{"crash": true, "normal stop": false} {
			t.Run(read.step+"/"+name, func(t *testing.T) {
				f := newServerStopFixture(t, adapter.OutcomeCompleted, adapter.OutcomeCompleted)
				cutShortStop(t, f, read.capability, crash, 3)
				stored, err := f.base.store.GetOperation(f.operation.Record.OperationID)
				if err != nil {
					t.Fatal(err)
				}
				if step := operationStep(stored.Record, read.step); step.Status != protocolstate.StepRunning || step.Attempt != 1 {
					t.Fatalf("interrupted %s = %s/%d, want running/1", read.step, step.Status, step.Attempt)
				}
				requireStopServerState(t, f, protocolstate.ServerReady)

				done, err := stopTestEngine(t, f, f.base.store, 3).Run(context.Background(), f.operation.Record.OperationID)
				if err != nil || done.Record.Status != protocolstate.OperationSucceeded {
					t.Fatalf("next run = %s, %v, %s; want succeeded", done.Record.Status, err, done.Record.Error)
				}
				for _, step := range done.Record.Steps {
					want := 1
					if step.StepID == read.step {
						want = 2
					}
					if step.Attempt != want {
						t.Errorf("%s attempt = %d, want %d", step.StepID, step.Attempt, want)
					}
				}
				for _, capability := range []string{"game.save.request", "execution.unit.graceful_stop"} {
					if got := countStopCalls(f, capability); got != 1 {
						t.Errorf("%s calls = %d, want 1", capability, got)
					}
				}
				requireStopServerState(t, f, protocolstate.ServerStopped)
			})
		}
	}
}

// TestServerStopRepeatedInspectionUsesTheNewAnswer finds the target stopped
// when the inspection is repeated. Nothing is saved or stopped.
func TestServerStopRepeatedInspectionUsesTheNewAnswer(t *testing.T) {
	observedAt := time.Now().UTC().Format(time.RFC3339Nano)
	for _, read := range stopInspections {
		t.Run(read.step, func(t *testing.T) {
			f := newServerStopFixture(t, adapter.OutcomeCompleted, adapter.OutcomeCompleted)
			cutShortStop(t, f, read.capability, true, 3)
			fake, output := f.base.hosting, `{"instance_ref":`+startTestInstance+`,"state":"stopped","observed_at":"`+observedAt+`"}`
			message := "The exact provider instance is not active; no game-save or runtime-stop call was issued."
			if read.step == stopInspectUnitStep {
				fake, output = f.base.execution, `{"unit_ref":`+startTestUnit+`,"state":"stopped","observed_at":"`+observedAt+`"}`
				message = "The exact execution unit is not running; no game-save or stop call was issued."
			}
			if err := fake.SetScript(read.capability, fakeadapter.Reply{Outcome: adapter.OutcomeCompleted, Output: json.RawMessage(output), ObservedAt: time.Now().UTC()}); err != nil {
				t.Fatal(err)
			}
			done, err := stopTestEngine(t, f, f.base.store, 3).Run(context.Background(), f.operation.Record.OperationID)
			if err != nil || done.Record.Status != protocolstate.OperationFailed {
				t.Fatalf("next run = %s, %v; want failed", done.Record.Status, err)
			}
			var failure struct {
				Message string `json:"message"`
			}
			if err := json.Unmarshal(done.Record.Error, &failure); err != nil || failure.Message != message {
				t.Errorf("failure message = %q, %v; want %q", failure.Message, err, message)
			}
			for _, capability := range []string{"game.save.request", "execution.unit.graceful_stop"} {
				if got := countStopCalls(f, capability); got != 0 {
					t.Errorf("%s calls = %d, want 0", capability, got)
				}
			}
		})
	}
}

// TestServerStopInspectionStopsAtTheAttemptLimit cuts the only allowed attempt
// short. The stop waits for an operator with the server still ready.
func TestServerStopInspectionStopsAtTheAttemptLimit(t *testing.T) {
	f := newServerStopFixture(t, adapter.OutcomeCompleted, adapter.OutcomeCompleted)
	cutShortStop(t, f, "hosting.instance.inspect", false, 1)
	before := countStopCalls(f, "hosting.instance.inspect")
	held, err := stopTestEngine(t, f, f.base.store, 1).Run(context.Background(), f.operation.Record.OperationID)
	if err != nil || held.Record.Status != protocolstate.OperationNeedsOperator {
		t.Fatalf("next run = %s, %v; want needs_operator", held.Record.Status, err)
	}
	var failure struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(held.Record.Error, &failure); err != nil || failure.Code != "core.operation.retry_limit" {
		t.Errorf("held error code = %q, %v; want core.operation.retry_limit", failure.Code, err)
	}
	if got := countStopCalls(f, "hosting.instance.inspect"); got != before {
		t.Errorf("inspections after the limit = %d, want none after the first %d", got, before)
	}
	requireStopServerState(t, f, protocolstate.ServerReady)
}

// TestServerStopKeepsOnlyItsInspections never repeats the save or the stop as
// an interrupted read, nor a step of another operation.
func TestServerStopKeepsOnlyItsInspections(t *testing.T) {
	w := &ServerStopWorkflow{}
	stop := store.OperationRecord{OperationType: "server.stop"}
	ref := json.RawMessage(`{"kind":"operation"}`)
	for step, kept := range map[string]bool{stopInspectInstanceStep: true, stopInspectUnitStep: true,
		stopSaveGameStep: false, stopRuntimeStep: false, "unknown-step": false} {
		if got := w.RetryInterruptedRead(stop, store.OperationStep{StepID: step}); got != kept {
			t.Errorf("keep interrupted %s = %v, want %v", step, got, kept)
		}
		want := ResolutionNeedsOperator
		if kept {
			want = ResolutionSafeToRetry
		}
		got, err := w.Reconcile(context.Background(), stop, store.OperationStep{StepID: step, ExternalOperationRef: ref})
		if err != nil || got.State != want || string(got.ExternalOperationRef) != string(ref) {
			t.Errorf("reconcile %s = %+v, %v; want %s with its reference", step, got, err, want)
		}
	}
	if w.RetryInterruptedRead(store.OperationRecord{OperationType: "server.start"}, store.OperationStep{StepID: stopInspectUnitStep}) {
		t.Error("a step of another operation was kept")
	}
}
