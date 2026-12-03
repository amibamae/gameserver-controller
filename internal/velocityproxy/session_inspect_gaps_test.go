package velocityproxy

import (
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

// TestSessionInspectFailsClosedThroughInvoke pins the proxy-session
// observations that a retry after an outcome_unknown transfer must not treat
// as proof the player is still on the source backend (conformance
// requirements L85; vector velocity-transfer-outcome-unknown-reconciliation).
// Each case is driven through the registry Invoke path. Only a fresh,
// connected observation reports a backend; disconnected and unusable
// observations report no backend, and a future-dated or stale observation
// degrades to unknown stamped with the adapter clock, not the claimed time.
func TestSessionInspectFailsClosedThroughInvoke(t *testing.T) {
	const sessionID = "proxy-session-003"
	cases := map[string]struct {
		observed    SessionObservation
		wantState   string
		wantBackend string
		wantAt      time.Time
	}{
		"disconnected": {
			observed:  SessionObservation{State: Disconnected, ObservedAt: testNow.Add(-2 * time.Second)},
			wantState: "disconnected", wantAt: testNow.Add(-2 * time.Second),
		},
		"disconnected carrying a stale backend": {
			observed:  SessionObservation{State: Disconnected, BackendID: "velocity-lobby", ObservedAt: testNow.Add(-2 * time.Second)},
			wantState: "disconnected", wantAt: testNow.Add(-2 * time.Second),
		},
		"future-dated by one second": {
			observed:  SessionObservation{State: Connected, BackendID: "velocity-lobby", ObservedAt: testNow.Add(time.Second)},
			wantState: "unknown", wantAt: testNow,
		},
		"future-dated disconnected": {
			observed:  SessionObservation{State: Disconnected, ObservedAt: testNow.Add(time.Second)},
			wantState: "unknown", wantAt: testNow,
		},
		"unknown state": {
			observed:  SessionObservation{State: SessionUnknown, ObservedAt: testNow.Add(-2 * time.Second)},
			wantState: "unknown", wantAt: testNow.Add(-2 * time.Second),
		},
		"connected without a backend": {
			observed:  SessionObservation{State: Connected, ObservedAt: testNow.Add(-2 * time.Second)},
			wantState: "unknown", wantAt: testNow.Add(-2 * time.Second),
		},
		"zero observation time": {
			observed:  SessionObservation{State: Connected, BackendID: "velocity-lobby"},
			wantState: "unknown", wantAt: testNow,
		},
		"other backend reported exactly": {
			observed:  SessionObservation{State: Connected, BackendID: "paper-other", ObservedAt: testNow.Add(-2 * time.Second)},
			wantState: "connected", wantBackend: "paper-other", wantAt: testNow.Add(-2 * time.Second),
		},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.bridge.sessions[sessionID] = test.observed
			input := sessionInput{ProxyInstanceRef: proxyInstance, ProxySessionID: sessionID, MaximumObservationAgeSeconds: 30}
			response, output := h.mustInvoke("integration.proxy.session.inspect", input)
			if response.Result.Outcome != adapter.OutcomeCompleted {
				t.Fatalf("outcome = %s, want completed", response.Result.Outcome)
			}
			if output["connection_state"] != test.wantState {
				t.Fatalf("connection_state = %v, want %s", output["connection_state"], test.wantState)
			}
			if got, _ := output["current_backend_id"].(string); got != test.wantBackend {
				t.Fatalf("current_backend_id = %q, want %q", got, test.wantBackend)
			}
			if output["observed_at"] != test.wantAt.Format(time.RFC3339) {
				t.Fatalf("observed_at = %v, want %s", output["observed_at"], test.wantAt.Format(time.RFC3339))
			}
			if output["proxy_session_id"] != sessionID {
				t.Fatalf("proxy_session_id = %v", output["proxy_session_id"])
			}
		})
	}
}
