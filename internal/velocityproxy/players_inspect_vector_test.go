package velocityproxy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Requirement (protocol/conformance/requirements.md, Proxy routing and
// player transfer): a player count is used only when it is fresh and bound to
// the exact backend target, and it never proves zero or drain otherwise.
// Vector: proxy-backend-players-inspect-freshness.json.
//
// Each case's request runs through the registry (which checks the output
// against the published schema) against a staging adapter. The clock reads
// the case's evaluation time, and the proxy holds the case's count for the
// backend and instance the response names, observed at its observed_at.
// Where the vector marks the count usable, or the observation unknown, the
// adapter must return exactly the published response. A stale, future-dated,
// untimestamped or other-backend count gives unknown with no count, so it
// can never prove zero.
//
// No core code reads a player count yet; that part of L101 is not tested
// here.

// playersInspectWantState is the observation state the adapter reports for
// each case. An empty state means the adapter refuses the request.
var playersInspectWantState = map[string]string{
	"fresh-exact-target-count":                           "observed",
	"stale-count-is-unusable":                            "unknown",
	"maximum-age-boundary-is-inclusive":                  "observed",
	"future-dated-count-is-unusable":                     "unknown",
	"unknown-count-cannot-prove-zero":                    "unknown",
	"fresh-count-for-different-backend-is-unusable":      "unknown",
	"target-instance-environment-mismatch-is-unusable":   "",
	"observed-count-without-timestamp-is-schema-invalid": "unknown",
}

type playersInspectCase struct {
	CaseID         string          `json:"case_id"`
	EvaluationTime time.Time       `json:"evaluation_time"`
	Request        playersInput    `json:"request"`
	Response       json.RawMessage `json:"response"`
}

type playersInspectExpectation struct {
	CaseID           string `json:"case_id"`
	ObservationState string `json:"observation_state"`
	CountUsable      bool   `json:"count_usable"`
}

func TestPlayersInspectVectorCasesThroughTheAdapter(t *testing.T) {
	cases, expected := loadPlayersInspectVector(t)
	if len(cases) != len(playersInspectWantState) {
		t.Fatalf("the vector has %d cases, the test expects %d", len(cases), len(playersInspectWantState))
	}
	for _, c := range cases {
		t.Run(c.CaseID, func(t *testing.T) {
			want, ok := playersInspectWantState[c.CaseID]
			if !ok {
				t.Fatalf("case %s is not in the test table", c.CaseID)
			}
			_, output, err := playersStagingHarness(t, c).invoke("integration.proxy.backend.players.inspect", c.Request)
			if want == "" {
				if err == nil || err.Error() != backendTargetOutsideEnvironment {
					t.Fatalf("err = %v, want %q", err, backendTargetOutsideEnvironment)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if output["observation_state"] != want {
				t.Fatalf("observation_state = %v, want %s: %v", output["observation_state"], want, output)
			}
			if want == "unknown" && len(output) != 2 {
				t.Fatalf("an unknown observation carries more than its target: %v", output)
			}
			if expected[c.CaseID].CountUsable || expected[c.CaseID].ObservationState == "unknown" {
				requireSameJSON(t, output, c.Response)
			}
		})
	}
}

// playersStagingHarness builds a staging adapter whose clock reads the case's
// evaluation time and whose proxy holds the response's count for the backend
// and instance the response names.
func playersStagingHarness(t *testing.T, c playersInspectCase) *harness {
	t.Helper()
	var published struct {
		Target             BackendTarget `json:"target"`
		ActiveSessionCount *int64        `json:"active_session_count"`
		ObservedAt         time.Time     `json:"observed_at"`
	}
	if err := json.Unmarshal(c.Response, &published); err != nil {
		t.Fatal(err)
	}
	h := newStagingHarness(t, c.Request.Target.BackendID)
	h.adapter.now = func() time.Time { return c.EvaluationTime }
	observedRef := published.Target.InstanceRef
	h.bridge.backends[published.Target.BackendID] = BackendObservation{
		Registration:   Registered,
		InstanceRef:    &observedRef,
		Address:        backendAddress,
		Routable:       true,
		ActiveSessions: published.ActiveSessionCount,
		ObservedAt:     published.ObservedAt,
	}
	return h
}

// loadPlayersInspectVector returns the vector's cases and its expected
// evaluation for each.
func loadPlayersInspectVector(t *testing.T) ([]playersInspectCase, map[string]playersInspectExpectation) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "protocol", "conformance", "test-vectors", "proxy-backend-players-inspect-freshness.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vector struct {
		Input struct {
			Evaluations []playersInspectCase `json:"evaluations"`
		} `json:"input"`
		Expected struct {
			Evaluations []playersInspectExpectation `json:"evaluations"`
		} `json:"expected"`
	}
	if err := json.Unmarshal(raw, &vector); err != nil {
		t.Fatal(err)
	}
	expected := make(map[string]playersInspectExpectation, len(vector.Expected.Evaluations))
	for _, evaluation := range vector.Expected.Evaluations {
		expected[evaluation.CaseID] = evaluation
	}
	return vector.Input.Evaluations, expected
}
