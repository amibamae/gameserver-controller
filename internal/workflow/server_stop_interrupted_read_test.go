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
	} else if attempts == 1 {
		want = nil // The stop fails, which ends the run normally.
	}
	if _, err := engine.Run(ctx, f.operation.Record.OperationID); !errors.Is(err, want) {
		t.Fatalf("interrupted run error = %v, want %v", err, want)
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

// requireStopCalls checks how often the stop asked for a save and a stop.
func requireStopCalls(t *testing.T, f serverStopFixture, want int) {
	t.Helper()
	for _, capability := range []string{"game.save.request", "execution.unit.graceful_stop"} {
		if got := countStopCalls(f, capability); got != want {
			t.Errorf("%s calls = %d, want %d", capability, got, want)
		}
	}
}

// requireStopLock checks whether the stop still holds its server's lock.
func requireStopLock(t *testing.T, f serverStopFixture, held bool) {
	t.Helper()
	lock, err := f.base.store.GetResourceLock(store.LogicalServerLockScope(startTestEnvID, startTestServerID))
	if !held {
		if !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("server lock = %q, %v; want none", lock.OperationID, err)
		}
		return
	}
	if err != nil || lock.OperationID != f.operation.Record.OperationID {
		t.Fatalf("server lock = %q, %v; want the stop's", lock.OperationID, err)
	}
}

// requireInterruptedInspection checks that the first attempt of stepID is
// still running, as a crash leaves it.
func requireInterruptedInspection(t *testing.T, f serverStopFixture, stepID string) {
	t.Helper()
	stored, err := f.base.store.GetOperation(f.operation.Record.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if step := operationStep(stored.Record, stepID); step.Status != protocolstate.StepRunning || step.Attempt != 1 {
		t.Fatalf("interrupted %s = %s/%d, want running/1", stepID, step.Status, step.Attempt)
	}
}

// requireRepeatedOnce runs the stop to its end and checks that only stepID
// needed a second attempt.
func requireRepeatedOnce(t *testing.T, f serverStopFixture, stepID string) {
	t.Helper()
	done, err := stopTestEngine(t, f, f.base.store, 3).Run(context.Background(), f.operation.Record.OperationID)
	if err != nil || done.Record.Status != protocolstate.OperationSucceeded {
		t.Fatalf("next run = %s, %v, %s; want succeeded", done.Record.Status, err, done.Record.Error)
	}
	for _, step := range done.Record.Steps {
		want := 1
		if step.StepID == stepID {
			want = 2
		}
		if step.Attempt != want {
			t.Errorf("%s attempt = %d, want %d", step.StepID, step.Attempt, want)
		}
	}
	requireStopCalls(t, f, 1)
	requireStopServerState(t, f, protocolstate.ServerStopped)
}

// requireStopFailure runs the stop again and checks how it failed.
func requireStopFailure(t *testing.T, f serverStopFixture, message string) {
	t.Helper()
	if _, err := stopTestEngine(t, f, f.base.store, 3).Run(context.Background(), f.operation.Record.OperationID); err != nil {
		t.Fatal(err)
	}
	requireFailedStop(t, f, message)
}

// requireFailedStop checks that the stop failed with message before the save,
// and released a server it could not confirm as healthy.
func requireFailedStop(t *testing.T, f serverStopFixture, message string) {
	t.Helper()
	stored, err := f.base.store.GetOperation(f.operation.Record.OperationID)
	if err != nil || stored.Record.Status != protocolstate.OperationFailed {
		t.Fatalf("stop = %s, %v; want failed", stored.Record.Status, err)
	}
	var failure struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(stored.Record.Error, &failure); err != nil || failure.Message != message {
		t.Errorf("failure message = %q, %v; want %q", failure.Message, err, message)
	}
	requireStopCalls(t, f, 0)
	requireStopLock(t, f, false)
	requireStopServerState(t, f, protocolstate.ServerDegraded)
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
				requireInterruptedInspection(t, f, read.step)
				requireStopServerState(t, f, protocolstate.ServerReady)
				requireRepeatedOnce(t, f, read.step)
			})
		}
	}
}

// requireWaitingStop runs the stop until an accepted answer makes it wait for
// the next scan.
func requireWaitingStop(t *testing.T, f serverStopFixture) {
	t.Helper()
	waiting, err := stopTestEngine(t, f, f.base.store, 3).Run(context.Background(), f.operation.Record.OperationID)
	if err != nil || waiting.Record.Status != protocolstate.OperationWaiting {
		t.Fatalf("stop = %s, %v; want waiting", waiting.Record.Status, err)
	}
	requireStopServerState(t, f, protocolstate.ServerReady)
}

// TestServerStopRepeatsAnInspectionWithoutAnAnswer gets an accepted or unknown
// answer to an inspection, which is repeated like one that was cut short.
func TestServerStopRepeatsAnInspectionWithoutAnAnswer(t *testing.T) {
	for _, read := range stopInspections {
		for _, outcome := range []adapter.Outcome{adapter.OutcomeAccepted, adapter.OutcomeUnknown} {
			t.Run(read.step+"/"+string(outcome), func(t *testing.T) {
				f := newServerStopFixture(t, adapter.OutcomeCompleted, adapter.OutcomeCompleted)
				now := time.Now().UTC()
				fake, output := f.base.hosting, `{"instance_ref":`+startTestInstance+`,"state":"active"`
				if read.step == stopInspectUnitStep {
					fake, output = f.base.execution, `{"unit_ref":`+startTestUnit+`,"state":"running"`
				}
				healthy := json.RawMessage(output + `,"observed_at":"` + now.Format(time.RFC3339Nano) + `"}`)
				if err := fake.SetScript(read.capability,
					fakeadapter.Reply{Outcome: outcome, Output: healthy, ObservedAt: now},
					fakeadapter.Reply{Outcome: adapter.OutcomeCompleted, Output: healthy, ObservedAt: now}); err != nil {
					t.Fatal(err)
				}
				if outcome == adapter.OutcomeAccepted {
					requireWaitingStop(t, f)
				}
				requireRepeatedOnce(t, f, read.step)
			})
		}
	}
}

// TestServerStopRepeatedInspectionRefusedBehindAProxy puts the server behind a
// proxy while the controller is down. The inspection is refused for good, so
// the stop fails and releases the server instead of waiting for an operator.
func TestServerStopRepeatedInspectionRefusedBehindAProxy(t *testing.T) {
	for _, read := range stopInspections {
		t.Run(read.step, func(t *testing.T) {
			f := newServerStopFixture(t, adapter.OutcomeCompleted, adapter.OutcomeCompleted)
			cutShortStop(t, f, read.capability, true, 3)
			before := countStopCalls(f, read.capability)
			routed := ServerStopProfile{GameReleaseID: startTestRelease, UnitRef: json.RawMessage(startTestUnit), ProxyRouted: true}
			workflow, err := NewServerStopWorkflow(f.base.store, f.base.registry, f.base.schemas, &staticStopProfileResolver{profile: routed})
			if err != nil {
				t.Fatal(err)
			}
			f.workflow = workflow
			requireStopFailure(t, f, "The server is now behind a proxy whose drain is not integrated; no game save or stop call was issued.")
			if got := countStopCalls(f, read.capability); got != before {
				t.Errorf("%s calls = %d, want no more than the first %d", read.capability, got, before)
			}
		})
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
			requireStopFailure(t, f, message)
		})
	}
}

// stopInspectionCallFailed is the failure of an inspection that got no reply.
const stopInspectionCallFailed = "The adapter call failed before a side effect was confirmed."

// TestServerStopFailsAnInspectionThatTimesOut gets no reply while the
// controller keeps running. The inspection is not repeated.
func TestServerStopFailsAnInspectionThatTimesOut(t *testing.T) {
	for _, read := range stopInspections {
		t.Run(read.step, func(t *testing.T) {
			f := newServerStopFixture(t, adapter.OutcomeCompleted, adapter.OutcomeCompleted)
			engine, calls := stopTestEngine(t, f, f.base.store, 3), 0
			registry := engine.adapters
			engine.adapters = engineR5Adapters{registry, func(ctx context.Context, adapterID string, request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
				if request.Params.Capability != read.capability {
					return registry.Invoke(ctx, adapterID, request)
				}
				calls++
				return adapter.InvokeResponse{}, &adapter.InvocationError{Cause: context.DeadlineExceeded}
			}}
			if _, err := engine.Run(context.Background(), f.operation.Record.OperationID); err != nil || calls != 1 {
				t.Fatalf("run = %v after %d inspections, want one", err, calls)
			}
			requireFailedStop(t, f, stopInspectionCallFailed)
		})
	}
}

// TestServerStopFailsAnInspectionCutShortOnItsLastAttempt stops the controller
// normally during the only allowed attempt. The stop fails and releases the
// server, because a held stop cannot be resumed.
func TestServerStopFailsAnInspectionCutShortOnItsLastAttempt(t *testing.T) {
	for _, read := range stopInspections {
		t.Run(read.step, func(t *testing.T) {
			f := newServerStopFixture(t, adapter.OutcomeCompleted, adapter.OutcomeCompleted)
			cutShortStop(t, f, read.capability, false, 1)
			requireFailedStop(t, f, stopInspectionCallFailed)
		})
	}
}

// TestServerStopInspectionStopsAtTheAttemptLimit crashes the controller during
// the only allowed attempt. The stop waits for an operator with the server
// still ready and locked.
func TestServerStopInspectionStopsAtTheAttemptLimit(t *testing.T) {
	f := newServerStopFixture(t, adapter.OutcomeCompleted, adapter.OutcomeCompleted)
	cutShortStop(t, f, "hosting.instance.inspect", true, 1)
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
	requireStopLock(t, f, true)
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
