package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// scriptStopInstance and scriptStopUnit make the next inspections report state.
func scriptStopInstance(t *testing.T, f serverStopFixture, state string) {
	t.Helper()
	now := time.Now().UTC()
	output := fmt.Sprintf(`{"instance_ref":%s,"state":%q,"observed_at":%q}`, startTestInstance, state, now.Format(time.RFC3339Nano))
	if err := f.base.hosting.SetScript("hosting.instance.inspect",
		fakeadapter.Reply{Outcome: adapter.OutcomeCompleted, Output: json.RawMessage(output), ObservedAt: now}); err != nil {
		t.Fatal(err)
	}
}

func scriptStopUnit(t *testing.T, f serverStopFixture, state string) {
	t.Helper()
	now := time.Now().UTC()
	output := fmt.Sprintf(`{"unit_ref":%s,"state":%q,"observed_at":%q}`, startTestUnit, state, now.Format(time.RFC3339Nano))
	if err := f.base.execution.SetScript("execution.unit.inspect",
		fakeadapter.Reply{Outcome: adapter.OutcomeCompleted, Output: json.RawMessage(output), ObservedAt: now}); err != nil {
		t.Fatal(err)
	}
}

// degradeStopServer runs the fixture's stop against an instance reported as
// stopped. That stop fails and leaves the server degraded.
func degradeStopServer(t *testing.T, f serverStopFixture) store.LogicalServer {
	t.Helper()
	scriptStopInstance(t, f, "stopped")
	failed, err := f.engine.Run(context.Background(), f.operation.Record.OperationID)
	if err != nil || failed.Record.Status != protocolstate.OperationFailed {
		t.Fatalf("seed stop = %s, %v; want failed", failed.Record.Status, err)
	}
	return requireStopServerState(t, f, protocolstate.ServerDegraded)
}

func requireStopServerState(t *testing.T, f serverStopFixture, want protocolstate.ServerState) store.LogicalServer {
	t.Helper()
	server, err := f.base.store.GetLogicalServer(startTestEnvID, startTestServerID)
	if err != nil || server.Record.LifecycleState != want {
		t.Fatalf("server = %s, %v; want %s", server.Record.LifecycleState, err, want)
	}
	return server.Record
}

// runDegradedStop plans, accepts and runs another stop. Accepting it needs the
// server's lock, so this also proves that the stop before it released the lock.
func runDegradedStop(t *testing.T, f serverStopFixture, id string, proof byte) store.OperationRecord {
	t.Helper()
	operation := stopOperationRecord(f.base.schemas.ProtocolVersion(), json.RawMessage(`{}`))
	operation.OperationID, operation.IdempotencyKey = id, id
	steps, err := f.workflow.BuildPlan(context.Background(), operation)
	if err != nil {
		t.Fatal(err)
	}
	operation.Steps = steps
	if _, _, err := f.base.store.AcceptOperation(operation, testProof(proof), []string{store.LogicalServerLockScope(startTestEnvID, startTestServerID)}); err != nil {
		t.Fatal(err)
	}
	finished, err := f.engine.Run(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return finished.Record
}

// TestServerStopSavesAndStopsADegradedServer stops a degraded server whose
// instance and unit run. It takes the same saved, graceful path as a ready one.
func TestServerStopSavesAndStopsADegradedServer(t *testing.T) {
	f := newServerStopFixture(t, adapter.OutcomeCompleted, adapter.OutcomeCompleted)
	degradeStopServer(t, f)
	scriptStopInstance(t, f, "active")

	stopped := runDegradedStop(t, f, "stop-degraded", 32)
	if stopped.Status != protocolstate.OperationSucceeded {
		t.Fatalf("stop = %s, error %s", stopped.Status, stopped.Error)
	}
	server := requireStopServerState(t, f, protocolstate.ServerStopped)
	began := server.LifecycleEvents[len(server.LifecycleEvents)-2]
	if began.FromState != protocolstate.ServerDegraded || began.ToState != protocolstate.ServerStopping {
		t.Fatalf("stop began with %s -> %s, want degraded -> stopping", began.FromState, began.ToState)
	}
	if saves := stopSaveCalls(f); saves != 1 {
		t.Fatalf("game saved %d times, want 1", saves)
	}
}

// TestServerStopLeavesAnUnusableDegradedServerDegraded stops a degraded server
// that cannot be saved. Each stop fails before the save, records no lifecycle
// transition, and does not keep the server locked.
func TestServerStopLeavesAnUnusableDegradedServerDegraded(t *testing.T) {
	for _, test := range []struct{ name, instance, unit, want string }{
		{"instance down", "stopped", "running", "The exact provider instance is not active; no game-save or runtime-stop call was issued."},
		{"game process dead", "active", "failed", "The exact execution unit is not running; no game-save or stop call was issued."},
		{"instance unknown", "unknown", "running", "The exact provider instance was not confirmed active; no game-save or runtime-stop call was issued."},
		{"game process starting", "active", "starting", "The exact execution unit was not confirmed running; no game-save or stop call was issued."},
		{"game process stopping", "active", "stopping", "The exact execution unit was not confirmed running; no game-save or stop call was issued."},
		{"game process unknown", "active", "unknown", "The exact execution unit was not confirmed running; no game-save or stop call was issued."},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newServerStopFixture(t, adapter.OutcomeCompleted, adapter.OutcomeCompleted)
			before := degradeStopServer(t, f)
			for i, id := range []string{"stop-unusable-1", "stop-unusable-2"} {
				scriptStopInstance(t, f, test.instance)
				scriptStopUnit(t, f, test.unit)
				failed := runDegradedStop(t, f, id, byte(32+i))
				if failed.Status != protocolstate.OperationFailed || !strings.Contains(string(failed.Error), test.want) {
					t.Fatalf("%s = %s, %s; want failed with %q", id, failed.Status, failed.Error, test.want)
				}
			}
			after := requireStopServerState(t, f, protocolstate.ServerDegraded)
			if len(after.LifecycleEvents) != len(before.LifecycleEvents) {
				t.Fatalf("failed stops recorded %d lifecycle events, want none", len(after.LifecycleEvents)-len(before.LifecycleEvents))
			}
			if saves := stopSaveCalls(f); saves != 0 {
				t.Fatalf("game saved %d times, want 0", saves)
			}
		})
	}
}

func stopSaveCalls(f serverStopFixture) int {
	saves := 0
	for _, call := range f.base.game.Calls() {
		if call.Params.Capability == "game.save.request" {
			saves++
		}
	}
	return saves
}

// TestServerStopNeverStopsADegradedServerWithoutASave gives a degraded server a
// save that is rejected or has no clear answer. Its unit must keep running.
func TestServerStopNeverStopsADegradedServerWithoutASave(t *testing.T) {
	for _, test := range []struct {
		name      string
		outcome   adapter.Outcome
		operation protocolstate.OperationStatus
		server    protocolstate.ServerState
	}{
		{"rejected", adapter.OutcomeCompleted, protocolstate.OperationFailed, protocolstate.ServerFailed},
		{"unknown", adapter.OutcomeUnknown, protocolstate.OperationNeedsOperator, protocolstate.ServerStopping},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newServerStopFixture(t, test.outcome, adapter.OutcomeCompleted)
			degradeStopServer(t, f)
			scriptStopInstance(t, f, "active")
			if test.outcome == adapter.OutcomeCompleted {
				output := strings.Replace(startStopR3SaveOutput(startTestServerID, startTestInstance, startTestRelease, "rejected"), `"outcome"`, `"reason_code":"save_disabled","outcome"`, 1)
				if err := f.base.game.SetScript("game.save.request",
					fakeadapter.Reply{Outcome: test.outcome, Output: json.RawMessage(output), ObservedAt: time.Now().UTC()}); err != nil {
					t.Fatal(err)
				}
			}
			if finished := runDegradedStop(t, f, "stop-unsaved", 32); finished.Status != test.operation {
				t.Fatalf("stop = %s, %s; want %s", finished.Status, finished.Error, test.operation)
			}
			requireStopServerState(t, f, test.server)
			for _, call := range f.base.execution.Calls() {
				if call.Params.Capability == "execution.unit.graceful_stop" {
					t.Fatal("the unit was stopped without a confirmed save")
				}
			}
		})
	}
}
