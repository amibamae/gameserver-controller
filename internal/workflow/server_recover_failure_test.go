package workflow

import (
	"errors"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

// TestServerRecoverRefusesBeforeAnyMutation covers the evidence that ends
// recovery before the drain: a false alarm, unknown health, an inactive
// instance and a unit that is not running. Nothing is drained, saved,
// restarted or registered, the server keeps its state, and no attempt of
// the recovery budget is spent.
func TestServerRecoverRefusesBeforeAnyMutation(t *testing.T) {
	tests := []struct {
		name    string
		script  func(*testing.T, *recoverFixture)
		message string
	}{
		{"false alarm: health check healthy", func(t *testing.T, f *recoverFixture) {
			f.script(t, f.game, "game.health.check", recoverHealthReply("healthy", "pass"))
		}, "The game health check reported healthy, so recovery is not needed; no drain, save or restart was issued."},
		{"health unknown", func(t *testing.T, f *recoverFixture) {
			f.script(t, f.game, "game.health.check", recoverHealthReply("unknown", "unknown"))
		}, "The game health check could not establish the server's health; recovery requires an observed unhealthy or degraded result, so no drain, save or restart was issued."},
		{"provider instance stopped", func(t *testing.T, f *recoverFixture) {
			f.script(t, f.hosting, "hosting.instance.inspect", recoverInstanceReply("stopped"))
		}, "The exact provider instance is not active; server.recover never creates or replaces an instance, and no drain, save or restart was issued."},
		{"unit already stopped", func(t *testing.T, f *recoverFixture) {
			f.script(t, f.execution, "execution.unit.inspect", recoverUnitReply("stopped", ""))
		}, "The execution unit is not running; server.recover restarts only a running runtime, so no drain, save or restart was issued."},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newRecoverFixture(t)
			test.script(t, f)
			settled := f.run(t)
			code, message := operationError(t, settled.Record.Error)
			if settled.Record.Status != protocolstate.OperationFailed || code != "core.safety.precondition_unmet" || message != test.message {
				t.Fatalf("status/code/message = %s/%s/%q", settled.Record.Status, code, message)
			}
			for _, capability := range []string{"integration.proxy.backend.drain", "game.save.request", "execution.unit.restart"} {
				if got := f.log.count(capability); got != 0 {
					t.Fatalf("%s calls = %d, want 0", capability, got)
				}
			}
			f.requireNotRegistered(t)
			f.requireNoHostingMutation(t)
			if state := f.server(t).LifecycleState; state != protocolstate.ServerReady {
				t.Fatalf("server state = %s, want ready", state)
			}
			attempts, err := f.store.RecoveryAttempts(startTestEnvID, startTestServerID)
			if err != nil || len(attempts) != 0 {
				t.Fatalf("recovery attempts = %#v, %v; a refusal before the drain spends none", attempts, err)
			}
			requireFailureResultUnchanged(t, f, settled.Record.Result, test.message)
		})
	}
}

func requireFailureResultUnchanged(t *testing.T, f *recoverFixture, result []byte, message string) {
	t.Helper()
	if !validOperationResult(f.schemas, f.storedOperation(t), result, false) {
		t.Fatalf("failure result is not a valid operation result: %s", result)
	}
	if got := string(stepField(result, "outcome_summary")); got != `"Server recovery stopped before any mutation; the backend, game and runtime were left unchanged."` {
		t.Fatalf("failure summary = %s", got)
	}
	unresolved := stepField(result, "unresolved_conditions")
	want := `[{"condition_id":"server.recover.precondition_unmet","description":` + string(quotedJSON(message)) + `}]`
	if !equalJSON(unresolved, []byte(want)) || string(stepField(result, "partial")) != "false" {
		t.Fatalf("unresolved/partial = %s/%s", unresolved, stepField(result, "partial"))
	}
}

// TestServerRecoverFailedOrUnknownSaveNeverRestarts drives a save that
// fails, is unknown or is rejected. The backend stays drained, nothing is
// restarted or registered, and the operation waits for an operator: an
// adapter error on a mutating save may have taken effect, and a rejected
// save cannot satisfy the restart input schema.
func TestServerRecoverFailedOrUnknownSaveNeverRestarts(t *testing.T) {
	unknownSave := recoverSaveReply()
	unknownSave.Outcome = adapter.OutcomeUnknown
	unknownSave.Output = []byte(`{"target":` + recoverTestTarget + `,"release_id":"` + startTestRelease + `","outcome":"outcome_unknown","observed_at":"2026-12-04T12:00:00Z","reconciliation_ref":{"adapter_id":"game.paper","environment_id":"staging","resource_kind":"operation","external_id":"save-ambiguous"}}`)
	rejectedSave := completedReply(`{"target":` + recoverTestTarget + `,"release_id":"` + startTestRelease + `","outcome":"rejected","reason_code":"save_disabled","observed_at":"2026-12-04T12:00:00Z"}`)
	tests := []struct {
		name    string
		reply   fakeadapter.Reply
		status  protocolstate.OperationStatus
		state   protocolstate.ServerState
		code    string
		message string
	}{
		{"save call fails", fakeadapter.Reply{Err: errors.New("save-all flush failed")}, protocolstate.OperationNeedsOperator, protocolstate.ServerDraining,
			"core.reconciliation.operator_required", "Automatic reconciliation cannot safely determine the external outcome."},
		{"save outcome unknown", unknownSave, protocolstate.OperationNeedsOperator, protocolstate.ServerDraining,
			"core.reconciliation.operator_required", "Automatic reconciliation cannot safely determine the external outcome."},
		{"save rejected", rejectedSave, protocolstate.OperationNeedsOperator, protocolstate.ServerDraining,
			"core.compatibility.capability_unavailable", "The exact adapter capability recorded for this step is unavailable or incompatible."},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newRecoverFixture(t)
			f.script(t, f.game, "game.save.request", test.reply)
			settled := f.run(t)
			code, message := operationError(t, settled.Record.Error)
			if settled.Record.Status != test.status || code != test.code || message != test.message {
				t.Fatalf("status/code/message = %s/%s/%q", settled.Record.Status, code, message)
			}
			if got := f.log.count("integration.proxy.backend.drain"); got != 1 {
				t.Fatalf("drain calls = %d, want the backend drained once", got)
			}
			if got := f.log.count("execution.unit.restart"); got != 0 {
				t.Fatalf("restart calls = %d without a confirmed save", got)
			}
			f.requireNotRegistered(t)
			f.requireNoHostingMutation(t)
			if state := f.server(t).LifecycleState; state != test.state {
				t.Fatalf("server state = %s, want %s", state, test.state)
			}
		})
	}
}

// TestServerRecoverUncertainDrainNeedsOperator leaves an unknown drain for
// an operator: no save, restart or registration follows it.
func TestServerRecoverUncertainDrainNeedsOperator(t *testing.T) {
	f := newRecoverFixture(t)
	f.script(t, f.proxy, "integration.proxy.backend.drain", fakeadapter.Reply{Err: &adapter.InvocationError{MayHaveSideEffects: true, Cause: errors.New("proxy timeout")}})
	settled := f.run(t)
	code, _ := operationError(t, settled.Record.Error)
	if settled.Record.Status != protocolstate.OperationNeedsOperator || code != "core.reconciliation.operator_required" {
		t.Fatalf("status/code = %s/%s", settled.Record.Status, code)
	}
	for _, capability := range []string{"game.save.request", "execution.unit.restart"} {
		if got := f.log.count(capability); got != 0 {
			t.Fatalf("%s calls = %d after an uncertain drain", capability, got)
		}
	}
	f.requireNotRegistered(t)
}

// TestServerRecoverRejectedDrainFailsWithoutSave fails the operation when
// the proxy rejects the drain. The game still runs as before, so the server
// is degraded, from which a later recovery is accepted.
func TestServerRecoverRejectedDrainFailsWithoutSave(t *testing.T) {
	f := newRecoverFixture(t)
	f.script(t, f.proxy, "integration.proxy.backend.drain", recoverProxyReply("rejected", "registered", "routable"))
	settled := f.run(t)
	_, message := operationError(t, settled.Record.Error)
	if settled.Record.Status != protocolstate.OperationFailed || message != "The proxy rejected the backend drain; no game save or restart was issued." {
		t.Fatalf("status/message = %s/%q", settled.Record.Status, message)
	}
	if f.log.count("game.save.request") != 0 || f.server(t).LifecycleState != protocolstate.ServerDegraded {
		t.Fatalf("save calls = %d, state = %s", f.log.count("game.save.request"), f.server(t).LifecycleState)
	}
}
