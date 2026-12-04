package workflow

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
)

// This file scripts the server.recover fixture adapters. Every output is
// schema-valid and bound to the fixture's exact server, instance, unit,
// release and backend unless a test changes it.

const recoverUnitOperationRef = `{"adapter_id":"execution.fake","environment_id":"staging","resource_kind":"unit-operation","external_id":"restart-ambiguous"}`

// recoverNow marks a scripted timestamp that the recording adapter replaces
// with the time of the call, so evidence is ordered the way it was observed
// and not the way it was scripted.
const recoverNow = "@recover-now@"

func recoverTimestamp() string { return recoverNow }

func completedReply(output string) fakeadapter.Reply {
	return fakeadapter.Reply{Outcome: adapter.OutcomeCompleted, Output: json.RawMessage(output), ObservedAt: time.Now().UTC()}
}

func recoverInstanceReply(state string) fakeadapter.Reply {
	return completedReply(fmt.Sprintf(`{"instance_ref":%s,"state":%q,"observed_at":%q}`, startTestInstance, state, recoverTimestamp()))
}

func recoverHealthReply(health, result string) fakeadapter.Reply {
	return completedReply(fmt.Sprintf(`{"server_id":%q,"environment_id":%q,"instance_ref":%s,"game_release_id":%q,"health":%q,"diagnostics_redacted":true,"observed_at":%q,"check_results":[{"check_id":%q,"check_version":"1","result":%q,"observed_at":%q}]}`,
		startTestServerID, startTestEnvID, startTestInstance, startTestRelease, health, recoverTimestamp(), recoverTestHealthID, result, recoverTimestamp()))
}

// recoverUnitReply is a restart-capable inspection of the exact unit.
func recoverUnitReply(state, runtimeID string) fakeadapter.Reply {
	runtime := ""
	if runtimeID != "" {
		runtime = fmt.Sprintf(`,"runtime_id":%q`, runtimeID)
	}
	return completedReply(fmt.Sprintf(`{"unit_ref":%s,"state":%q,"observed_at":%q,"release_ref":%q,"target":%s%s}`,
		startTestUnit, state, recoverTimestamp(), startTestRelease, recoverTestTarget, runtime))
}

func recoverProxyReply(outcome, state, routability string) fakeadapter.Reply {
	return completedReply(fmt.Sprintf(`{"target":%s,"request_outcome":%q,"registration_state":%q,"routability":%q,"observed_at":%q}`,
		recoverTestProxyTarget, outcome, state, routability, recoverTimestamp()))
}

func recoverSaveReply() fakeadapter.Reply {
	now := recoverTimestamp()
	return completedReply(fmt.Sprintf(`{"target":%s,"release_id":%q,"outcome":"confirmed","observed_at":%q,"saved_at":%q}`,
		recoverTestTarget, startTestRelease, now, now))
}

func recoverRestartReply() fakeadapter.Reply {
	return completedReply(fmt.Sprintf(`{"unit_ref":%s,"target":%s,"release_id":%q,"previous_runtime_id":%q,"runtime_id":%q,"outcome":"completed","state":"running","clean_stop_confirmed":true,"force_used":false,"persistent_data_preserved":true,"observed_at":%q}`,
		startTestUnit, recoverTestTarget, startTestRelease, recoverTestOldRuntime, recoverTestNewRuntime, recoverTimestamp()))
}

func recoverUnknownRestartReply() fakeadapter.Reply {
	reply := completedReply(fmt.Sprintf(`{"unit_ref":%s,"target":%s,"release_id":%q,"previous_runtime_id":%q,"outcome":"outcome_unknown","state":"unknown","clean_stop_confirmed":false,"force_used":false,"persistent_data_preserved":true,"observed_at":%q,"external_operation_ref":%s}`,
		startTestUnit, recoverTestTarget, startTestRelease, recoverTestOldRuntime, recoverTimestamp(), recoverUnitOperationRef))
	reply.Outcome = adapter.OutcomeUnknown
	reply.ExternalOperationRef = json.RawMessage(recoverUnitOperationRef)
	return reply
}

// recoverReadinessReply reports every required check with results, in
// order, for runtimeID.
func recoverReadinessReply(runtimeID string, results ...string) fakeadapter.Reply {
	checks := make([]any, len(recoverTestChecks))
	for i, check := range recoverTestChecks {
		entry := map[string]any{"check_id": check.CheckID, "check_version": check.CheckVersion, "result": results[i], "observed_at": recoverTimestamp()}
		if results[i] != "pass" {
			entry["reason_code"] = "paper_not_ready"
		}
		checks[i] = entry
	}
	// The map holds strings and decoded JSON only, so encoding cannot fail.
	output, _ := json.Marshal(map[string]any{
		"server_id": startTestServerID, "environment_id": startTestEnvID, "instance_ref": json.RawMessage(startTestInstance),
		"game_release_id": startTestRelease, "observed_at": recoverTimestamp(), "runtime_id": runtimeID, "check_results": checks,
	})
	return completedReply(string(output))
}

func (f *recoverFixture) script(t *testing.T, fake *fakeadapter.Scripted, capability string, replies ...fakeadapter.Reply) {
	t.Helper()
	if err := fake.SetScript(capability, replies...); err != nil {
		t.Fatal(err)
	}
}

// scriptHappyPath scripts an unhealthy Paper server whose restart, new
// runtime and readiness all succeed.
func (f *recoverFixture) scriptHappyPath(t *testing.T) {
	t.Helper()
	f.script(t, f.hosting, "hosting.instance.inspect", recoverInstanceReply("active"))
	f.script(t, f.game, "game.health.check", recoverHealthReply("unhealthy", "fail"))
	f.script(t, f.execution, "execution.unit.inspect", recoverUnitReply("running", recoverTestOldRuntime), recoverUnitReply("running", recoverTestNewRuntime))
	f.script(t, f.proxy, "integration.proxy.backend.drain", recoverProxyReply("confirmed", "draining", "not_routable"))
	f.script(t, f.game, "game.save.request", recoverSaveReply())
	f.script(t, f.execution, "execution.unit.restart", recoverRestartReply())
	f.script(t, f.game, "game.readiness.check", recoverReadinessReply(recoverTestNewRuntime, "pass", "pass", "pass"))
	f.script(t, f.proxy, "integration.proxy.backend.register", recoverProxyReply("confirmed", "registered", "routable"))
}

// requireNoHostingMutation fails when any hosting create or destroy call
// was made: a game failure never replaces the instance.
func (f *recoverFixture) requireNoHostingMutation(t *testing.T) {
	t.Helper()
	for _, capability := range []string{"hosting.instance.create", "hosting.instance.destroy"} {
		if got := f.log.count(capability); got != 0 {
			t.Fatalf("%s calls = %d, want 0", capability, got)
		}
	}
}

// requireNotRegistered fails when the backend was re-registered.
func (f *recoverFixture) requireNotRegistered(t *testing.T) {
	t.Helper()
	if got := f.log.count("integration.proxy.backend.register"); got != 0 {
		t.Fatalf("register calls = %d, want 0: %v", got, f.log.snapshot())
	}
}

// operationError returns the stored operation's error code and message.
func operationError(t *testing.T, raw json.RawMessage) (string, string) {
	t.Helper()
	var failure struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &failure); err != nil {
		t.Fatalf("decode operation error %s: %v", raw, err)
	}
	return failure.Code, failure.Message
}
