package velocityproxy

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

// The bridge drains and unregisters by backend ID alone. These tests check
// that the adapter first makes sure the backend belongs to the requested
// instance, so a late request for a replaced VM cannot touch the VM that
// replaced it.

const (
	guardDrain      = "integration.proxy.backend.drain"
	guardUnregister = "integration.proxy.backend.unregister"
)

// guardSeenAt is a proxy observation time that differs from the adapter clock.
var guardSeenAt = testNow.Add(-5 * time.Second)

func guardObservation(state RegistrationState, ref *ResourceRef) BackendObservation {
	return BackendObservation{Registration: state, InstanceRef: ref, Address: backendAddress, Routable: state == Registered, ObservedAt: guardSeenAt}
}

// changedRef returns the target instance's reference with one change.
func changedRef(change func(*ResourceRef)) *ResourceRef {
	ref := instance
	change(&ref)
	return &ref
}

func requireRefusal(t *testing.T, response adapter.InvokeResponse, output map[string]any, routability, reason string, observedAt time.Time) {
	t.Helper()
	requireActionState(t, output, "rejected", "unknown", routability)
	if output["reason_code"] != reason {
		t.Errorf("reason_code = %v, want %s", output["reason_code"], reason)
	}
	if want := observedAt.Format(time.RFC3339); output["observed_at"] != want {
		t.Errorf("observed_at = %v, want %s", output["observed_at"], want)
	}
	if response.Result.Outcome != adapter.OutcomeCompleted {
		t.Errorf("envelope outcome = %s, want completed", response.Result.Outcome)
	}
	requireSameTarget(t, output, target)
}

func TestDrainAndUnregisterRefuseABackendNotProvenToBeTheInstance(t *testing.T) {
	const otherInstanceReason, invalidReason = "backend_bound_to_other_instance", "backend_observation_invalid"
	untimed := guardObservation(Registered, &instance)
	untimed.ObservedAt = time.Time{}
	cases := map[string]struct {
		observed            BackendObservation
		inspectErr          error
		routability, reason string
		observedAt          time.Time
	}{
		"registered for another instance": {observed: guardObservation(Registered, &otherInstance), routability: "not_routable", reason: otherInstanceReason, observedAt: guardSeenAt},
		"draining for another instance":   {observed: guardObservation(Draining, &otherInstance), routability: "not_routable", reason: otherInstanceReason, observedAt: guardSeenAt},
		"same ID from another adapter": {observed: guardObservation(Registered, changedRef(func(r *ResourceRef) { r.AdapterID = "hosting.other" })),
			routability: "not_routable", reason: otherInstanceReason, observedAt: guardSeenAt},
		"same ID in another environment": {observed: guardObservation(Registered, changedRef(func(r *ResourceRef) { r.EnvironmentID = "staging" })),
			routability: "not_routable", reason: otherInstanceReason, observedAt: guardSeenAt},
		"same ID of another kind": {observed: guardObservation(Registered, changedRef(func(r *ResourceRef) { r.ResourceKind = "container" })),
			routability: "not_routable", reason: otherInstanceReason, observedAt: guardSeenAt},
		"proxy cannot be inspected":      {inspectErr: errors.New("timeout"), routability: "unknown", reason: "backend_inspection_unavailable", observedAt: testNow},
		"registered without an instance": {observed: guardObservation(Registered, nil), routability: "unknown", reason: invalidReason, observedAt: testNow},
		"draining without an instance":   {observed: guardObservation(Draining, nil), routability: "unknown", reason: invalidReason, observedAt: testNow},
		"unknown registration":           {observed: guardObservation(Unknown, &instance), routability: "unknown", reason: invalidReason, observedAt: testNow},
		"unrecognized registration":      {observed: guardObservation("paused", &instance), routability: "unknown", reason: invalidReason, observedAt: testNow},
		"no observation time":            {observed: untimed, routability: "unknown", reason: invalidReason, observedAt: testNow},
	}
	for name, test := range cases {
		for _, capability := range []string{guardDrain, guardUnregister} {
			t.Run(name+"/"+capability, func(t *testing.T) {
				h := newHarness(t)
				h.bridge.backends["paper-main"] = test.observed
				h.bridge.inspectErr = test.inspectErr
				response, output := h.mustInvoke(capability, backendInput{Target: target})
				if len(h.bridge.actions) != 0 {
					t.Errorf("the proxy was changed: %v", h.bridge.actions)
				}
				if !reflect.DeepEqual(h.bridge.backends["paper-main"], test.observed) {
					t.Errorf("backend = %+v, want it untouched", h.bridge.backends["paper-main"])
				}
				requireRefusal(t, response, output, test.routability, test.reason, test.observedAt)
			})
		}
	}
}

// The instance's address does not matter: taking players away from the
// requested instance is safe even when its address moved or is unknown.
func TestDrainAndUnregisterStillChangeTheExactInstance(t *testing.T) {
	cases := map[string]struct {
		observed BackendObservation
		setup    func(*harness)
	}{
		"registered":       {observed: guardObservation(Registered, &instance)},
		"already draining": {observed: guardObservation(Draining, &instance)},
		"address changed": {observed: guardObservation(Registered, &instance),
			setup: func(h *harness) { h.ips[instance.ExternalID] = netip.MustParseAddr("203.0.113.99") }},
		"address unavailable": {observed: guardObservation(Registered, &instance),
			setup: func(h *harness) { delete(h.ips, instance.ExternalID) }},
	}
	actions := map[string]struct{ call, state string }{
		guardDrain:      {"drain", "draining"},
		guardUnregister: {"unregister", "unregistered"},
	}
	for name, test := range cases {
		for capability, want := range actions {
			t.Run(name+"/"+want.call, func(t *testing.T) {
				h := newHarness(t)
				h.bridge.backends["paper-main"] = test.observed
				if test.setup != nil {
					test.setup(h)
				}
				_, output := h.mustInvoke(capability, backendInput{Target: target})
				requireActionState(t, output, "confirmed", want.state, "not_routable")
				if !reflect.DeepEqual(h.bridge.actions, []string{want.call}) {
					t.Fatalf("proxy calls = %v, want one %s", h.bridge.actions, want.call)
				}
			})
		}
	}
}

// guardProxy answers the bridge API like the Velocity plugin: it drains and
// removes a backend by ID, whichever instance the backend belongs to.
type guardProxy struct {
	state         bridgeBackend
	inspectStatus int
	inspectBody   string
	requests      []string
}

func (p *guardProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.requests = append(p.requests, r.Method+" "+r.URL.Path)
	switch r.Method {
	case http.MethodGet:
		if p.inspectBody != "" || p.inspectStatus != 0 {
			w.WriteHeader(max(p.inspectStatus, http.StatusOK))
			_, _ = w.Write([]byte(p.inspectBody))
			return
		}
	case http.MethodPost:
		if p.state.Registration == "unregistered" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		p.state.Registration, p.state.Routable = "draining", false
	case http.MethodDelete:
		p.state = guardProxyBackend("unregistered", nil)
	}
	_ = json.NewEncoder(w).Encode(p.state)
}

func guardProxyBackend(registration string, ref *ResourceRef) bridgeBackend {
	state := bridgeBackend{BackendID: "paper-main", Registration: registration, InstanceRef: ref, ObservedAt: guardSeenAt}
	if ref != nil {
		address := backendAddress
		state.Address, state.Routable = &address, registration == "registered"
	}
	return state
}

// newGuardHTTPHarness runs the adapter over the real HTTP bridge client.
func newGuardHTTPHarness(t *testing.T, proxy *guardProxy) *harness {
	t.Helper()
	h := newHarness(t)
	h.adapter.bridge = newTestBridge(t, proxy.ServeHTTP)
	return h
}

const (
	guardGET    = "GET /v1/backends/paper-main"
	guardPOST   = "POST /v1/backends/paper-main/drain"
	guardDELETE = "DELETE /v1/backends/paper-main"
)

func TestDrainAndUnregisterOverHTTPSendNoChangeWhenRefused(t *testing.T) {
	const invalidReason = "backend_observation_invalid"
	other := guardProxyBackend("registered", &otherInstance)
	otherDraining := guardProxyBackend("draining", &otherInstance)
	cases := map[string]struct {
		proxy               guardProxy
		routability, reason string
		observedAt          time.Time
	}{
		"another instance":          {guardProxy{state: other}, "not_routable", "backend_bound_to_other_instance", guardSeenAt},
		"another draining instance": {guardProxy{state: otherDraining}, "not_routable", "backend_bound_to_other_instance", guardSeenAt},
		"inspection fails":          {guardProxy{inspectStatus: http.StatusBadGateway}, "unknown", "backend_inspection_unavailable", testNow},
		"inspection refused":        {guardProxy{inspectStatus: http.StatusForbidden}, "unknown", "backend_inspection_unavailable", testNow},
		"not JSON":                  {guardProxy{inspectBody: "<html>"}, "unknown", invalidReason, testNow},
		"another backend":           {guardProxy{inspectBody: strings.Replace(registeredBackendJSON, "paper-main", "lobby", 1)}, "unknown", invalidReason, testNow},
		"no instance":               {guardProxy{state: guardProxyBackend("registered", nil)}, "unknown", invalidReason, testNow},
	}
	for name, test := range cases {
		for _, capability := range []string{guardDrain, guardUnregister} {
			t.Run(name+"/"+capability, func(t *testing.T) {
				proxy := test.proxy
				response, output := newGuardHTTPHarness(t, &proxy).mustInvoke(capability, backendInput{Target: target})
				if !reflect.DeepEqual(proxy.requests, []string{guardGET}) {
					t.Errorf("requests = %v, want one inspection and no change", proxy.requests)
				}
				if !reflect.DeepEqual(proxy.state, test.proxy.state) {
					t.Errorf("backend = %+v, want it untouched", proxy.state)
				}
				requireRefusal(t, response, output, test.routability, test.reason, test.observedAt)
			})
		}
	}
}

// An unregistered backend belongs to no instance, so the request goes to the
// proxy as before: it refuses to drain the backend and removing it again
// changes nothing.
func TestDrainAndUnregisterOverHTTPReachTheProxyWhenAllowed(t *testing.T) {
	cases := map[string]struct {
		capability          string
		state               bridgeBackend
		requests            []string
		outcome, registered string
		reason              any
	}{
		"drain the instance":            {guardDrain, guardProxyBackend("registered", &instance), []string{guardGET, guardPOST, guardGET}, "confirmed", "draining", nil},
		"drain it again":                {guardDrain, guardProxyBackend("draining", &instance), []string{guardGET, guardPOST, guardGET}, "confirmed", "draining", nil},
		"drain an unregistered backend": {guardDrain, guardProxyBackend("unregistered", nil), []string{guardGET, guardPOST, guardGET}, "rejected", "unregistered", "proxy_action_not_attempted"},
		"unregister the instance":       {guardUnregister, guardProxyBackend("registered", &instance), []string{guardGET, guardDELETE, guardGET}, "confirmed", "unregistered", nil},
		"unregister after a drain":      {guardUnregister, guardProxyBackend("draining", &instance), []string{guardGET, guardDELETE, guardGET}, "confirmed", "unregistered", nil},
		"unregister again":              {guardUnregister, guardProxyBackend("unregistered", nil), []string{guardGET, guardDELETE, guardGET}, "confirmed", "unregistered", nil},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			proxy := &guardProxy{state: test.state}
			_, output := newGuardHTTPHarness(t, proxy).mustInvoke(test.capability, backendInput{Target: target})
			requireActionState(t, output, test.outcome, test.registered, "not_routable")
			if output["reason_code"] != test.reason {
				t.Errorf("reason_code = %v, want %v", output["reason_code"], test.reason)
			}
			if !reflect.DeepEqual(proxy.requests, test.requests) {
				t.Errorf("requests = %v, want %v", proxy.requests, test.requests)
			}
		})
	}
}

// If another instance takes the backend over after the check, the change is
// already sent, but it is never confirmed for the requested instance.
func TestDrainAndUnregisterOverHTTPNeverConfirmATakeover(t *testing.T) {
	for _, capability := range []string{guardDrain, guardUnregister} {
		t.Run(capability, func(t *testing.T) {
			proxy := &guardProxy{state: guardProxyBackend("registered", &instance)}
			h := newGuardHTTPHarness(t, proxy)
			h.adapter.bridge = newTestBridge(t, func(w http.ResponseWriter, r *http.Request) {
				proxy.ServeHTTP(w, r)
				if r.Method != http.MethodGet {
					proxy.state = guardProxyBackend("registered", &otherInstance)
				}
			})
			response, output := h.mustInvoke(capability, backendInput{Target: target})
			requireActionState(t, output, "accepted", "unknown", "not_routable")
			if output["reason_code"] != "postcondition_not_observed" || response.Result.Outcome != adapter.OutcomeAccepted {
				t.Fatalf("reason_code = %v, envelope outcome = %s", output["reason_code"], response.Result.Outcome)
			}
		})
	}
}
