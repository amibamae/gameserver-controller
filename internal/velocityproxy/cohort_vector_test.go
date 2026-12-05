package velocityproxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// Requirement (protocol/conformance/requirements.md, Proxy routing and
// player transfer): waiting-cohort membership is usable only when it is bound
// to the requested proxy instance and cohort, fresh, not future-dated and
// internally consistent. Vector: proxy-cohort-inspect-binding-and-freshness.json.
//
// Each case's request runs through the registry (which checks the output
// against the published schema) while the proxy reports the case's members at
// the case's observation time and the clock reads the case's evaluation time.
// Where the vector marks the response usable, the adapter must return exactly
// that response. Otherwise it must return unknown, or an observed result that
// is bound, fresh and consistent.
//
// The vector's other rule, that membership never authorizes a transfer by
// itself, needs a core consumer and is not tested here.

// cohortVectorWantState is the observation state the adapter reports for each
// case. Stale, future-dated, unknown and duplicate observations give unknown.
// For the unbound and inconsistent responses the adapter reports what it
// observed for the request it was given, so it can never produce them.
var cohortVectorWantState = map[string]string{
	"fresh-bound-membership":                    "observed",
	"maximum-age-boundary-is-inclusive":         "observed",
	"stale-membership-is-unusable":              "unknown",
	"future-dated-membership-is-unusable":       "unknown",
	"other-proxy-instance-is-unbound":           "observed",
	"other-cohort-is-unbound":                   "observed",
	"truncated-list-is-consistent":              "observed",
	"truncation-flag-contradicts-count":         "observed",
	"list-longer-than-session-count":            "observed",
	"list-longer-than-requested-maximum":        "observed",
	"unknown-observation-is-unusable":           "unknown",
	"unknown-with-membership-is-schema-invalid": "unknown",
	"duplicate-session-ids-are-schema-invalid":  "unknown",
}

type cohortVectorCase struct {
	CaseID         string          `json:"case_id"`
	EvaluationTime time.Time       `json:"evaluation_time"`
	Request        cohortInput     `json:"request"`
	Response       json.RawMessage `json:"response"`
}

func TestCohortVectorCasesThroughTheAdapter(t *testing.T) {
	cases, usable := loadCohortVector(t)
	if len(cases) != len(cohortVectorWantState) {
		t.Fatalf("the vector has %d cases, the test expects %d", len(cases), len(cohortVectorWantState))
	}
	for _, c := range cases {
		t.Run(c.CaseID, func(t *testing.T) {
			output := inspectCohortCase(t, c)
			want, ok := cohortVectorWantState[c.CaseID]
			if !ok {
				t.Fatalf("case %s is not in the test table", c.CaseID)
			}
			if output["observation_state"] != want {
				t.Fatalf("observation_state = %v, want %s: %v", output["observation_state"], want, output)
			}
			if problem := cohortOutputProblem(c.Request, output, c.EvaluationTime); problem != "" {
				t.Fatalf("the adapter's output is %s: %v", problem, output)
			}
			if usable[c.CaseID] {
				requireSameJSON(t, output, c.Response)
			}
		})
	}
}

// inspectCohortCase sets the proxy to report the case's response and invokes
// cohort inspect with the case's request at its evaluation time. A response
// that claims more sessions than it lists gets extra members, so the proxy
// holds session_count sessions.
func inspectCohortCase(t *testing.T, c cohortVectorCase) map[string]any {
	t.Helper()
	var published cohortOutput
	if err := json.Unmarshal(c.Response, &published); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t)
	h.adapter.now = func() time.Time { return c.EvaluationTime }
	if published.ObservationState != "observed" {
		h.bridge.cohortErr = errors.New("the proxy cannot observe the cohort")
	}
	if published.ObservedAt != nil {
		h.bridge.cohortObservedAt = *published.ObservedAt
	}
	h.bridge.cohorts[c.Request.WaitingCohortID] = proxyMembers(published)
	_, output := h.mustInvoke("integration.proxy.cohort.inspect", c.Request)
	return output
}

func proxyMembers(published cohortOutput) []string {
	var members []string
	if published.PlayerSessionIDs != nil {
		members = append(members, *published.PlayerSessionIDs...)
	}
	for published.SessionCount != nil && len(members) < *published.SessionCount {
		members = append(members, fmt.Sprintf("proxy-session-extra-%03d", len(members)+1))
	}
	return members
}

// cohortOutputProblem returns which vector rule an adapter output breaks, or
// "" when it breaks none.
func cohortOutputProblem(request cohortInput, output map[string]any, now time.Time) string {
	if !cohortOutputBound(request, output) {
		return "not bound to the request"
	}
	if output["observation_state"] != "observed" {
		if len(output) != 3 {
			return "unknown but carries membership"
		}
		return ""
	}
	observedAt, err := time.Parse(time.RFC3339Nano, fmt.Sprint(output["observed_at"]))
	if err != nil || observedAt.After(now) {
		return "not validly timed"
	}
	if now.Sub(observedAt) > time.Duration(request.MaximumObservationAgeSeconds)*time.Second {
		return "stale"
	}
	return cohortMembershipProblem(request, output)
}

func cohortOutputBound(request cohortInput, output map[string]any) bool {
	ref, err := json.Marshal(request.ProxyInstanceRef)
	if err != nil {
		return false
	}
	var want any
	if err := json.Unmarshal(ref, &want); err != nil {
		return false
	}
	return reflect.DeepEqual(output["proxy_instance_ref"], want) && output["waiting_cohort_id"] == request.WaitingCohortID
}

func cohortMembershipProblem(request cohortInput, output map[string]any) string {
	ids, _ := output["player_session_ids"].([]any)
	listed := float64(len(ids))
	count, _ := output["session_count"].(float64)
	truncated, _ := output["truncated"].(bool)
	if listed > float64(request.MaximumSessions) || listed > count {
		return "listing more sessions than allowed"
	}
	if truncated != (listed < count) {
		return "inconsistent about truncation"
	}
	return ""
}

func requireSameJSON(t *testing.T, output map[string]any, published json.RawMessage) {
	t.Helper()
	var want map[string]any
	if err := json.Unmarshal(published, &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(output, want) {
		t.Fatalf("output = %v, want the published response %v", output, want)
	}
}

// loadCohortVector returns the vector's cases and which of them the vector
// marks usable.
func loadCohortVector(t *testing.T) ([]cohortVectorCase, map[string]bool) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "protocol", "conformance", "test-vectors", "proxy-cohort-inspect-binding-and-freshness.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vector struct {
		Input struct {
			Evaluations []cohortVectorCase `json:"evaluations"`
		} `json:"input"`
		Expected struct {
			Evaluations []struct {
				CaseID           string `json:"case_id"`
				MembershipUsable bool   `json:"membership_usable"`
			} `json:"evaluations"`
		} `json:"expected"`
	}
	if err := json.Unmarshal(raw, &vector); err != nil {
		t.Fatal(err)
	}
	usable := make(map[string]bool, len(vector.Expected.Evaluations))
	for _, expected := range vector.Expected.Evaluations {
		usable[expected.CaseID] = expected.MembershipUsable
	}
	return vector.Input.Evaluations, usable
}
