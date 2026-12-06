package velocityproxy

import (
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// Requirement (protocol/conformance/requirements.md, Proxy routing and
// player transfer): routing needs an exact, schema-valid inspection; only a
// registered and routable backend routes, and contradictory pairs are
// invalid. Vector: proxy-backend-inspect-target-state-and-routability.json.
//
// Each case's request runs through the registry (which checks the output
// against the published schema) against a staging adapter whose proxy reports
// the case's response as its observation. Only the case the vector permits to
// route may come back routable. The contradictory pairs (unregistered or
// draining, yet routable) come back not routable, so the adapter never
// produces them.
//
// No core routing decision consumes the inspection yet; that part of L108 is
// not tested here.

// backendInspectWant is the registration state and routability the adapter
// reports for each case. An empty state means the adapter refuses the request.
var backendInspectWant = map[string][2]string{
	"registered-and-routable-exact-target":                   {"registered", "routable"},
	"registered-but-not-routable":                            {"registered", "not_routable"},
	"draining-backend-is-not-routable":                       {"draining", "not_routable"},
	"unregistered-backend-is-not-routable":                   {"unregistered", "not_routable"},
	"unknown-state-never-permits-routing":                    {"unknown", "unknown"},
	"inspection-response-for-different-instance":             {"unknown", "not_routable"},
	"instance-environment-mismatch-blocks-routing":           {"", ""},
	"unregistered-routable-contradiction-rejected-by-schema": {"unregistered", "not_routable"},
	"draining-routable-contradiction-rejected-by-schema":     {"draining", "not_routable"},
}

// backendTargetOutsideEnvironment is the error for a target whose instance is
// in another environment.
const backendTargetOutsideEnvironment = "backend target is outside this Velocity adapter's environment"

type backendInspectCase struct {
	CaseID   string       `json:"case_id"`
	Request  backendInput `json:"request"`
	Response struct {
		Target             BackendTarget `json:"target"`
		RegistrationState  string        `json:"registration_state"`
		Routability        string        `json:"routability"`
		ActiveSessionCount *int64        `json:"active_session_count"`
		ObservedAt         time.Time     `json:"observed_at"`
	} `json:"response"`
}

func TestBackendInspectVectorCasesThroughTheAdapter(t *testing.T) {
	cases, permitted := loadBackendInspectVector(t)
	if len(cases) != len(backendInspectWant) {
		t.Fatalf("the vector has %d cases, the test expects %d", len(cases), len(backendInspectWant))
	}
	for _, c := range cases {
		t.Run(c.CaseID, func(t *testing.T) {
			want, ok := backendInspectWant[c.CaseID]
			if !ok {
				t.Fatalf("case %s is not in the test table", c.CaseID)
			}
			h := stagingHarness(t, c)
			_, output, err := h.invoke("integration.proxy.backend.inspect", c.Request)
			if want[0] == "" {
				if err == nil || err.Error() != backendTargetOutsideEnvironment {
					t.Fatalf("err = %v, want %q", err, backendTargetOutsideEnvironment)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if output["registration_state"] != want[0] || output["routability"] != want[1] {
				t.Fatalf("state = %v/%v, want %s/%s", output["registration_state"], output["routability"], want[0], want[1])
			}
			if (output["routability"] == "routable") != permitted[c.CaseID] {
				t.Fatalf("routable = %v, but the vector permits routing = %v", output["routability"], permitted[c.CaseID])
			}
			requireBoundToRequest(t, output, c)
		})
	}
}

// stagingHarness builds an adapter for the vector's staging environment whose
// proxy reports the case's response as the backend observation.
func stagingHarness(t *testing.T, c backendInspectCase) *harness {
	t.Helper()
	h := newStagingHarness(t, c.Request.Target.BackendID)
	observedRef := c.Response.Target.InstanceRef
	h.bridge.backends[c.Request.Target.BackendID] = BackendObservation{
		Registration:   RegistrationState(c.Response.RegistrationState),
		InstanceRef:    &observedRef,
		Address:        backendAddress,
		Routable:       c.Response.Routability == "routable",
		ActiveSessions: c.Response.ActiveSessionCount,
		ObservedAt:     c.Response.ObservedAt,
	}
	return h
}

// newStagingHarness builds an adapter for the published vectors' staging
// environment. backendID resolves by instance IP, and the vectors' two
// instances have addresses.
func newStagingHarness(t *testing.T, backendID string) *harness {
	t.Helper()
	proxy := ResourceRef{AdapterID: "integration.velocity", EnvironmentID: "staging", ResourceKind: "proxy-instance", ExternalID: "velocity-staging-001"}
	h := newHarnessFor(t, Config{AdapterID: "integration.velocity", EnvironmentID: "staging", ProxyInstanceRef: proxy}, backendID)
	h.ips["instance-paper-test-001"] = backendIP
	h.ips["instance-paper-test-002"] = netip.MustParseAddr("203.0.113.21")
	return h
}

// requireBoundToRequest checks that the output names the requested target and
// carries the observation time.
func requireBoundToRequest(t *testing.T, output map[string]any, c backendInspectCase) {
	t.Helper()
	encoded, err := json.Marshal(c.Request.Target)
	if err != nil {
		t.Fatal(err)
	}
	var want any
	if err := json.Unmarshal(encoded, &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(output["target"], want) {
		t.Fatalf("target = %v, want the requested %v", output["target"], want)
	}
	if output["observed_at"] != c.Response.ObservedAt.UTC().Format(time.RFC3339) {
		t.Fatalf("observed_at = %v, want %s", output["observed_at"], c.Response.ObservedAt.UTC().Format(time.RFC3339))
	}
}

// loadBackendInspectVector returns the vector's cases and which of them the
// vector permits to route.
func loadBackendInspectVector(t *testing.T) ([]backendInspectCase, map[string]bool) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "protocol", "conformance", "test-vectors", "proxy-backend-inspect-target-state-and-routability.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vector struct {
		Input struct {
			Evaluations []backendInspectCase `json:"evaluations"`
		} `json:"input"`
		Expected struct {
			Evaluations []struct {
				CaseID           string `json:"case_id"`
				RoutingPermitted bool   `json:"routing_permitted"`
			} `json:"evaluations"`
		} `json:"expected"`
	}
	if err := json.Unmarshal(raw, &vector); err != nil {
		t.Fatal(err)
	}
	permitted := make(map[string]bool, len(vector.Expected.Evaluations))
	for _, expected := range vector.Expected.Evaluations {
		permitted[expected.CaseID] = expected.RoutingPermitted
	}
	return vector.Input.Evaluations, permitted
}
