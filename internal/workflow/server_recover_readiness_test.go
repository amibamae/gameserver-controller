package workflow

import (
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

// TestServerRecoverDoesNotRegisterBeforeFreshReadiness restarts the runtime
// and then presents readiness that must not re-open routing: a port that
// answers before Paper is ready, a Done line from the old runtime, a
// readiness evaluation older than its dispatch, and an inspection that
// still reports the old runtime. The backend stays drained.
func TestServerRecoverDoesNotRegisterBeforeFreshReadiness(t *testing.T) {
	const notFresh = "Fresh readiness of the restarted runtime was not proven ("
	tests := []struct {
		name    string
		script  func(*testing.T, *recoverFixture)
		message string
	}{
		{"port answers before Paper reports Done", func(t *testing.T, f *recoverFixture) {
			f.script(t, f.game, "game.readiness.check", recoverReadinessReply(recoverTestNewRuntime, "fail", "pass", "pass"))
		}, notFresh + `required readiness check "paper.startup-complete" did not pass at its declared version); the backend stays drained.`},
		{"readiness not yet established", func(t *testing.T, f *recoverFixture) {
			f.script(t, f.game, "game.readiness.check", recoverReadinessReply(recoverTestNewRuntime, "pass", "pass", "unknown"))
		}, notFresh + `required readiness check "paper.players-joinable" did not pass at its declared version); the backend stays drained.`},
		{"stale Done line from the old runtime", func(t *testing.T, f *recoverFixture) {
			f.script(t, f.game, "game.readiness.check", recoverReadinessReply(recoverTestOldRuntime, "pass", "pass", "pass"))
		}, notFresh + "readiness observation runtime_id does not match the started runtime); the backend stays drained."},
		{"readiness evaluated before its dispatch", func(t *testing.T, f *recoverFixture) {
			f.stamped.readinessAt = func() time.Time { return time.Now().UTC().Add(-2 * time.Minute) }
		}, notFresh + "readiness observation predates its dispatch by more than the 30s clock-skew allowance); the backend stays drained."},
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
			requireRestartedOnceNeverRegistered(t, f, protocolstate.ServerDegraded)
		})
	}
}

// TestServerRecoverRefusesReadinessWhenInspectionShowsOldRuntime stops
// before readiness when the post-restart inspection contradicts the
// restart and still reports the previous runtime.
func TestServerRecoverRefusesReadinessWhenInspectionShowsOldRuntime(t *testing.T) {
	tests := []struct {
		name    string
		after   string
		state   string
		message string
	}{
		{"previous runtime still reported", recoverTestOldRuntime, "running",
			"The unit inspection after the restart still reports the previous runtime_id; readiness was not checked and the backend stays drained."},
		{"unit failed after restart", "", "failed",
			"The execution unit is not running after the restart; readiness was not checked and the backend stays drained."},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newRecoverFixture(t)
			f.script(t, f.execution, "execution.unit.inspect", recoverUnitReply("running", recoverTestOldRuntime), recoverUnitReply(test.state, test.after))
			settled := f.run(t)
			_, message := operationError(t, settled.Record.Error)
			if settled.Record.Status != protocolstate.OperationFailed || message != test.message {
				t.Fatalf("status/message = %s/%q", settled.Record.Status, message)
			}
			if got := f.log.count("game.readiness.check"); got != 0 {
				t.Fatalf("readiness calls = %d for a runtime that was not replaced", got)
			}
			requireRestartedOnceNeverRegistered(t, f, protocolstate.ServerFailed)
		})
	}
}

// TestServerRecoverFailsWhenRegistrationIsNotConfirmed fails the operation
// when the proxy does not confirm the backend routable; the server is
// degraded, not ready.
func TestServerRecoverFailsWhenRegistrationIsNotConfirmed(t *testing.T) {
	f := newRecoverFixture(t)
	f.script(t, f.proxy, "integration.proxy.backend.register", recoverProxyReply("rejected", "draining", "not_routable"))
	settled := f.run(t)
	code, _ := operationError(t, settled.Record.Error)
	if settled.Record.Status != protocolstate.OperationFailed || code != "core.workflow.postcondition_unmet" {
		t.Fatalf("status/code = %s/%s", settled.Record.Status, code)
	}
	if state := f.server(t).LifecycleState; state != protocolstate.ServerDegraded {
		t.Fatalf("server state = %s, want degraded", state)
	}
	if want := `"Server recovery did not complete; the backend stays drained until fresh readiness of a new runtime is proven."`; string(stepField(settled.Record.Result, "outcome_summary")) != want {
		t.Fatalf("failure summary = %s", stepField(settled.Record.Result, "outcome_summary"))
	}
}

func requireRestartedOnceNeverRegistered(t *testing.T, f *recoverFixture, state protocolstate.ServerState) {
	t.Helper()
	if got := f.log.count("execution.unit.restart"); got != 1 {
		t.Fatalf("restart calls = %d, want 1", got)
	}
	f.requireNotRegistered(t)
	f.requireNoHostingMutation(t)
	if got := f.server(t).LifecycleState; got != state {
		t.Fatalf("server state = %s, want %s", got, state)
	}
}
