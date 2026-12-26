package workflow

import (
	"encoding/json"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// Requirement (protocol/conformance/requirements.md): game health results
// contain exactly one result per requested check, and the reported health is
// the one those results derive. Vector: game-health-unknown-not-healthy.json.

const (
	recoverHealthIncomplete = "The game health check did not return exactly one result for each requested check, so its verdict was not trusted; no drain, save or restart was issued."
	recoverHealthMismatch   = "The game health check reported a health that its own check results do not support; no drain, save or restart was issued."
	recoverHealthNotNeeded  = "The game health check reported healthy, so recovery is not needed; no drain, save or restart was issued."
	recoverHealthUnproven   = "The game health check could not establish the server's health; recovery requires an observed unhealthy or degraded result, so no drain, save or restart was issued."
)

// healthOperation is a recovery whose health step asked for the given checks
// and received the given output fields.
func healthOperation(input, output json.RawMessage) store.OperationRecord {
	return store.OperationRecord{Steps: []store.OperationStep{{
		StepID: recoverHealthStep, Status: protocolstate.StepSucceeded, Attempt: 1, Input: input, Output: output,
	}}}
}

func healthEvidence(t *testing.T, health string, checks ...string) store.OperationRecord {
	t.Helper()
	const target = `"server_id":"s","environment_id":"e","instance_ref":{"external_id":"i"},"game_release_id":"r"`
	results := make([]map[string]string, 0, len(checks)/2)
	for i := 0; i < len(checks); i += 2 {
		results = append(results, map[string]string{"check_id": checks[i], "result": checks[i+1]})
	}
	encoded, err := json.Marshal(results)
	if err != nil {
		t.Fatal(err)
	}
	return healthOperation(json.RawMessage(`{`+target+`,"required_check_ids":["tick","world"]}`),
		json.RawMessage(`{`+target+`,"health":"`+health+`","check_results":`+string(encoded)+`}`))
}

func requireRecoveryNeeded(t *testing.T, operation store.OperationRecord, want string) {
	t.Helper()
	got := ""
	if err := checkRecoveryNeeded(operation); err != nil {
		got = err.Error()
	}
	if got != want {
		t.Fatalf("refusal = %q, want %q", got, want)
	}
}

func TestRecoveryNeedsHealthThatItsChecksSupport(t *testing.T) {
	for _, test := range []struct {
		name, health string
		checks       []string
		want         string
	}{
		{"unhealthy with a failed check", "unhealthy", []string{"tick", "pass", "world", "fail"}, ""},
		{"a failure outweighs an unknown and a warning", "unhealthy", []string{"tick", "unknown", "world", "fail"}, ""},
		{"degraded with a warning", "degraded", []string{"tick", "warn", "world", "pass"}, ""},
		{"healthy", "healthy", []string{"tick", "pass", "world", "pass"}, recoverHealthNotNeeded},
		{"unknown", "unknown", []string{"tick", "warn", "world", "unknown"}, recoverHealthUnproven},
		{"unhealthy but every check passed", "unhealthy", []string{"tick", "pass", "world", "pass"}, recoverHealthMismatch},
		{"unhealthy but a check is unknown", "unhealthy", []string{"tick", "pass", "world", "unknown"}, recoverHealthMismatch},
		{"degraded but a check is unknown", "degraded", []string{"tick", "warn", "world", "unknown"}, recoverHealthMismatch},
		{"degraded but a check failed", "degraded", []string{"tick", "warn", "world", "fail"}, recoverHealthMismatch},
		{"healthy but a check failed", "healthy", []string{"tick", "pass", "world", "fail"}, recoverHealthMismatch},
		{"missing check", "unhealthy", []string{"tick", "fail"}, recoverHealthIncomplete},
		{"repeated check", "unhealthy", []string{"tick", "fail", "tick", "fail"}, recoverHealthIncomplete},
		{"unrequested check", "unhealthy", []string{"tick", "pass", "other", "fail"}, recoverHealthIncomplete},
		{"extra check", "unhealthy", []string{"tick", "pass", "world", "fail", "other", "fail"}, recoverHealthIncomplete},
		{"unreadable result", "unhealthy", []string{"tick", "fail", "world", "maybe"}, recoverHealthIncomplete},
	} {
		t.Run(test.name, func(t *testing.T) {
			requireRecoveryNeeded(t, healthEvidence(t, test.health, test.checks...), test.want)
		})
	}
}

func TestRecoveryRefusesUnreadableHealthEvidence(t *testing.T) {
	complete := healthEvidence(t, "unhealthy", "tick", "pass", "world", "fail")
	step := complete.Steps[0]
	output := decodeObject(step.Output)
	output["check_results"] = "none"
	requireRecoveryNeeded(t, healthOperation(step.Input, mustJSON(output)), recoverHealthIncomplete)

	input := decodeObject(step.Input)
	input["required_check_ids"] = "tick"
	requireRecoveryNeeded(t, healthOperation(mustJSON(input), step.Output), recoverHealthIncomplete)
}

// TestPublishedHealthVectorDoesNotStartARecovery also claims unhealthy for the
// published evidence, which derives unknown.
func TestPublishedHealthVectorDoesNotStartARecovery(t *testing.T) {
	var vector struct {
		Input struct {
			Asked    json.RawMessage `json:"health_input"`
			Observed json.RawMessage `json:"health_output"`
		} `json:"input"`
	}
	loadPublishedResultVector(t, "game-health-unknown-not-healthy.json", &vector)
	requireRecoveryNeeded(t, healthOperation(vector.Input.Asked, vector.Input.Observed), recoverHealthUnproven)

	claimed := decodeObject(vector.Input.Observed)
	claimed["health"] = "unhealthy"
	requireRecoveryNeeded(t, healthOperation(vector.Input.Asked, mustJSON(claimed)), recoverHealthMismatch)
}

// TestServerRecoverIgnoresUnsupportedHealthVerdicts runs the whole recovery.
// A verdict that is not supported ends it definitively: nothing is drained,
// the server keeps its state, no recovery attempt is spent, and no operator
// has to release the server.
func TestServerRecoverIgnoresUnsupportedHealthVerdicts(t *testing.T) {
	unrequested := recoverHealthReply("unhealthy", "fail")
	output := decodeObject(unrequested.Output)
	output["check_results"].([]any)[0].(map[string]any)["check_id"] = "never-requested"
	unrequested.Output = mustJSON(output)
	for _, test := range []struct {
		name  string
		reply fakeadapter.Reply
		want  string
	}{
		{"unhealthy over a passing check", recoverHealthReply("unhealthy", "pass"), recoverHealthMismatch},
		{"unhealthy without the requested check", unrequested, recoverHealthIncomplete},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newRecoverFixture(t)
			f.script(t, f.game, "game.health.check", test.reply)
			settled := f.run(t)
			if settled.Record.Status != protocolstate.OperationFailed {
				t.Fatalf("status = %s, want failed; calls = %v", settled.Record.Status, f.log.snapshot())
			}
			if code, message := operationError(t, settled.Record.Error); code != "core.safety.precondition_unmet" || message != test.want {
				t.Fatalf("code/message = %s/%q", code, message)
			}
			if got := f.log.count("integration.proxy.backend.drain"); got != 0 {
				t.Fatalf("drain calls = %d, want 0", got)
			}
			if state := f.server(t).LifecycleState; state != protocolstate.ServerReady {
				t.Fatalf("server state = %s, want ready", state)
			}
			if attempts, err := f.store.RecoveryAttempts(startTestEnvID, startTestServerID); err != nil || len(attempts) != 0 {
				t.Fatalf("recovery attempts = %#v, %v; want none", attempts, err)
			}
			requireFailureResultUnchanged(t, f, settled.Record.Result, test.want)
		})
	}
}
