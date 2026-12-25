package velocityproxy

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

// Requirement (protocol/conformance/requirements.md, Proxy routing and
// player transfer): drain and unregister establish completion only from a
// bound, schema-valid confirmed result, and an unknown outcome needs
// inspection before any retry. Vectors:
// proxy-backend-drain-unregister-state-confirmation.json and
// proxy-unknown-drain-unregister-requires-inspection.json.
//
// Each case runs drain or unregister through the registry (which checks the
// output against the published schema) against a staging adapter. The proxy
// accepts the action and then shows the case's state, refuses it, or loses
// the outcome. A valid, bound case must come back with the published outcome
// and state, and confirmed exactly when the vector confirms completion.
//
// The four invalid cases describe an output that names another instance, or
// claims confirmation with the wrong state. This adapter always names the
// requested target, so the test pins what it reports when the proxy shows
// that state instead (drainUnregisterInvalidCaseResults).
//
// Inspecting before a retry is the caller's duty, and no core code drains or
// unregisters yet; that part of L107 is not tested here.

type drainUnregisterCase struct {
	CaseID            string         `json:"case_id"`
	Action            string         `json:"action"`
	RequestOutcome    string         `json:"request_outcome"`
	RegistrationState string         `json:"registration_state"`
	Routability       string         `json:"routability"`
	TargetOverride    *BackendTarget `json:"output_target_override"`
}

type drainUnregisterExpectation struct {
	SchemaValid         bool `json:"schema_valid"`
	TargetBound         bool `json:"target_bound"`
	CompletionConfirmed bool `json:"completion_confirmed"`
}

// drainUnregisterEnvelope is the invocation outcome for each request outcome.
var drainUnregisterEnvelope = map[string]adapter.Outcome{
	"confirmed":       adapter.OutcomeCompleted,
	"accepted":        adapter.OutcomeAccepted,
	"rejected":        adapter.OutcomeCompleted,
	"outcome_unknown": adapter.OutcomeUnknown,
}

// drainUnregisterInvalidCaseResults is the request outcome, registration
// state and routability the adapter reports for each invalid case. A drain of a
// backend shown for another instance is refused before it is sent. A drain or
// unregister whose state does not hold is only accepted. Unregistered is
// instance-independent: once the backend name is unregistered no instance can
// be routed to, so that postcondition is confirmed for the requested target.
var drainUnregisterInvalidCaseResults = map[string][3]string{
	"drain-confirmed-wrong-instance":      {"rejected", "unknown", "not_routable"},
	"unregister-confirmed-wrong-instance": {"confirmed", "unregistered", "not_routable"},
	"drain-confirmed-wrong-state":         {"accepted", "registered", "unknown"},
	"unregister-confirmed-wrong-state":    {"accepted", "draining", "not_routable"},
}

func TestDrainUnregisterVectorCasesThroughTheAdapter(t *testing.T) {
	target, observedAt, cases, expected := loadDrainUnregisterVector(t)
	if len(cases) != len(expected) || len(cases) != 10 {
		t.Fatalf("the vector has %d cases and %d expectations, the test expects 10", len(cases), len(expected))
	}
	for _, c := range cases {
		t.Run(c.CaseID, func(t *testing.T) {
			want, ok := expected[c.CaseID]
			if !ok {
				t.Fatalf("case %s has no expectation", c.CaseID)
			}
			h := newStagingHarness(t, target.BackendID)
			proxyShowsCase(h, target, observedAt, c)
			response, output := h.mustInvoke("integration.proxy.backend."+c.Action, backendInput{Target: target})
			if response.Result.Outcome != drainUnregisterEnvelope[output["request_outcome"].(string)] {
				t.Fatalf("envelope outcome = %s for request_outcome %v", response.Result.Outcome, output["request_outcome"])
			}
			requireSameTarget(t, output, target)
			if invalid, ok := drainUnregisterInvalidCaseResults[c.CaseID]; ok {
				requireActionState(t, output, invalid[0], invalid[1], invalid[2])
				return
			}
			if !want.SchemaValid || !want.TargetBound {
				t.Fatalf("case %s is invalid in the vector but not in the test table", c.CaseID)
			}
			if confirmed := output["request_outcome"] == "confirmed"; confirmed != want.CompletionConfirmed {
				t.Fatalf("request_outcome = %v, but the vector confirms completion = %v", output["request_outcome"], want.CompletionConfirmed)
			}
			requireActionState(t, output, c.RequestOutcome, c.RegistrationState, c.Routability)
		})
	}
}

// proxyShowsCase makes the fake proxy produce the case: an unknown outcome
// loses the action, a rejection refuses it, and otherwise the action is
// accepted and the proxy then shows the case's state for the instance the
// case's output names.
func proxyShowsCase(h *harness, target BackendTarget, observedAt time.Time, c drainUnregisterCase) {
	h.bridge.actionApplies = false
	switch c.RequestOutcome {
	case "outcome_unknown":
		h.bridge.actionErr = errors.New("the proxy connection dropped")
		return
	case "rejected":
		h.bridge.actionErr = ErrNotAttempted
	}
	shown := target
	if c.TargetOverride != nil {
		shown = *c.TargetOverride
	}
	ref := shown.InstanceRef
	h.bridge.backends[target.BackendID] = BackendObservation{
		Registration: RegistrationState(c.RegistrationState),
		InstanceRef:  &ref,
		Address:      backendAddress,
		Routable:     c.Routability != "not_routable",
		ObservedAt:   observedAt,
	}
}

// requireSameTarget checks that the output names exactly the requested
// target, never the instance the proxy showed.
func requireSameTarget(t *testing.T, output map[string]any, target BackendTarget) {
	t.Helper()
	encoded, err := json.Marshal(output["target"])
	if err != nil {
		t.Fatal(err)
	}
	var got BackendTarget
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatal(err)
	}
	if got != target {
		t.Fatalf("output target = %+v, want the requested %+v", got, target)
	}
}

func requireActionState(t *testing.T, output map[string]any, outcome, state, routability string) {
	t.Helper()
	if output["request_outcome"] != outcome || output["registration_state"] != state || output["routability"] != routability {
		t.Fatalf("output = %v/%v/%v, want %s/%s/%s", output["request_outcome"], output["registration_state"], output["routability"], outcome, state, routability)
	}
}

// TestUnknownDrainAndUnregisterMatchThePublishedOutputs loses the outcome of a
// drain and an unregister and checks that each result matches the vector's
// published output: outcome_unknown, with unknown state and routability, so a
// caller must inspect before retrying.
func TestUnknownDrainAndUnregisterMatchThePublishedOutputs(t *testing.T) {
	vector := loadUnknownDrainUnregisterVector(t)
	for _, action := range []string{"drain", "unregister"} {
		t.Run(action, func(t *testing.T) {
			var published struct {
				ObservedAt time.Time `json:"observed_at"`
			}
			if err := json.Unmarshal(vector[action+"_output"], &published); err != nil {
				t.Fatal(err)
			}
			var input backendInput
			if err := json.Unmarshal(vector[action+"_input"], &input); err != nil {
				t.Fatal(err)
			}
			h := newStagingHarness(t, input.Target.BackendID)
			h.adapter.now = func() time.Time { return published.ObservedAt }
			h.bridge.actionErr = errors.New("the proxy connection dropped")
			response, output := h.mustInvoke("integration.proxy.backend."+action, input)
			if response.Result.Outcome != adapter.OutcomeUnknown {
				t.Fatalf("envelope outcome = %s, want outcome_unknown", response.Result.Outcome)
			}
			if output["reason_code"] != "proxy_action_outcome_unknown" {
				t.Fatalf("reason_code = %v, want proxy_action_outcome_unknown", output["reason_code"])
			}
			delete(output, "reason_code")
			requireSameJSON(t, output, vector[action+"_output"])
		})
	}
}

func loadDrainUnregisterVector(t *testing.T) (BackendTarget, time.Time, []drainUnregisterCase, map[string]drainUnregisterExpectation) {
	t.Helper()
	var vector struct {
		Input struct {
			Target     BackendTarget         `json:"target"`
			ObservedAt time.Time             `json:"observed_at"`
			Cases      []drainUnregisterCase `json:"cases"`
		} `json:"input"`
		Expected struct {
			CaseResults map[string]drainUnregisterExpectation `json:"case_results"`
		} `json:"expected"`
	}
	readVector(t, "proxy-backend-drain-unregister-state-confirmation.json", &vector)
	return vector.Input.Target, vector.Input.ObservedAt, vector.Input.Cases, vector.Expected.CaseResults
}

func loadUnknownDrainUnregisterVector(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	var vector struct {
		Input map[string]json.RawMessage `json:"input"`
	}
	readVector(t, "proxy-unknown-drain-unregister-requires-inspection.json", &vector)
	return vector.Input
}

func readVector(t *testing.T, name string, into any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "protocol", "conformance", "test-vectors", name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatal(err)
	}
}
