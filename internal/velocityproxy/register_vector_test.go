package velocityproxy

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

// Requirement (protocol/conformance/requirements.md, Proxy routing and
// player transfer): registration needs a current readiness assertion, and an
// accepted registration is not confirmed routing state. Vectors:
// proxy-register-accepted-not-routable.json and
// proxy-register-expired-readiness.json.
//
// Each vector's register input runs through the registry (which checks the
// output against the published schema) against a staging adapter whose clock
// reads the published output's observed_at.
//
// No workflow registers a backend yet, so withdrawing routing when the core
// moves a server to degraded or draining is not tested here.

type registerVector struct {
	Input struct {
		RegisterInput  registerInput   `json:"register_input"`
		RegisterOutput json.RawMessage `json:"register_output"`
	} `json:"input"`
}

func loadRegisterVector(t *testing.T, name string) (registerInput, map[string]any, time.Time) {
	t.Helper()
	var vector registerVector
	readVector(t, name, &vector)
	var published map[string]any
	if err := json.Unmarshal(vector.Input.RegisterOutput, &published); err != nil {
		t.Fatal(err)
	}
	observedAt, err := time.Parse(time.RFC3339, published["observed_at"].(string))
	if err != nil {
		t.Fatal(err)
	}
	return vector.Input.RegisterInput, published, observedAt
}

// registerAt invokes register at the given time and returns the envelope
// outcome and the output.
func registerAt(t *testing.T, h *harness, at time.Time, input registerInput) (adapter.Outcome, map[string]any) {
	t.Helper()
	h.adapter.now = func() time.Time { return at }
	response, output := h.mustInvoke("integration.proxy.backend.register", input)
	return response.Result.Outcome, output
}

// TestAcceptedRegistrationMatchesThePublishedOutput applies a registration the
// proxy then cannot confirm. The result is accepted with unknown state and
// routability, exactly as published, so it never permits routing.
func TestAcceptedRegistrationMatchesThePublishedOutput(t *testing.T) {
	input, published, at := loadRegisterVector(t, "proxy-register-accepted-not-routable.json")
	h := newStagingHarness(t, input.Target.BackendID)
	h.bridge.inspectErr = errors.New("the proxy cannot be inspected")
	outcome, output := registerAt(t, h, at, input)
	if outcome != adapter.OutcomeAccepted {
		t.Fatalf("envelope outcome = %s, want accepted", outcome)
	}
	if !reflect.DeepEqual(h.bridge.actions, []string{"register"}) {
		t.Fatalf("proxy actions = %v, want one register", h.bridge.actions)
	}
	requireReasonThenSame(t, output, "confirmation_unavailable", published)
}

// TestExpiredReadinessIsRejectedWithoutRegistering covers the expired
// readiness vector. Its assertion expires one second before it was observed,
// so the adapter refuses it as an invalid window before checking expiry; the
// published output gives readiness_assertion_expired. reason_code is
// free-form in the schema, so the test pins the adapter's code and compares
// the rest. The same assertion with a valid window that has since expired is
// refused with exactly the published output. Neither registers anything.
func TestExpiredReadinessIsRejectedWithoutRegistering(t *testing.T) {
	input, published, at := loadRegisterVector(t, "proxy-register-expired-readiness.json")
	cases := map[string]struct {
		expiresAt time.Time
		reason    string
	}{
		"published inverted window":       {input.ReadinessAssertion.ExpiresAt, "readiness_assertion_invalid"},
		"valid window expired before now": {at.Add(-3 * time.Second), "readiness_assertion_expired"},
		"valid window expiring at now":    {at, "readiness_assertion_expired"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			h := newStagingHarness(t, input.Target.BackendID)
			h.bridge.backends[input.Target.BackendID] = BackendObservation{Registration: Unregistered, ObservedAt: at}
			request := input
			request.ReadinessAssertion.ExpiresAt = c.expiresAt
			outcome, output := registerAt(t, h, at, request)
			if outcome != adapter.OutcomeCompleted {
				t.Fatalf("envelope outcome = %s, want completed", outcome)
			}
			if len(h.bridge.actions) != 0 {
				t.Fatalf("proxy actions = %v, want none", h.bridge.actions)
			}
			requireReasonThenSame(t, output, c.reason, published)
		})
	}
}

// requireReasonThenSame checks the output's reason_code, then that every
// other field equals the published output's.
func requireReasonThenSame(t *testing.T, output map[string]any, reason string, published map[string]any) {
	t.Helper()
	if output["reason_code"] != reason {
		t.Fatalf("reason_code = %v, want %s", output["reason_code"], reason)
	}
	got, want := withoutReason(output), withoutReason(published)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("output = %v, want the published %v", got, want)
	}
}

func withoutReason(fields map[string]any) map[string]any {
	copied := make(map[string]any, len(fields))
	for key, value := range fields {
		if key != "reason_code" {
			copied[key] = value
		}
	}
	return copied
}
