package controllerruntime_test

import (
	"net/http"
	"slices"
	"testing"

	runtime "github.com/amibamae/gameserver-controller/internal/controllerruntime"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

// TestManagementRunsARecovery submits server.recover over the management API.
// Repeating the request returns the same operation and calls no adapter.
func TestManagementRunsARecovery(t *testing.T) {
	fixture := runtime.NewManagementReferenceFixture(t)
	h := serveReferenceHTTP(t, fixture.OpenRecoverable(t))
	h.issueKey(t, append(slices.Clone(referenceLifecyclePermissions), "server.recover"))
	h.run(t, "server.define", protocolstate.ServerUnprovisioned)
	h.run(t, "server.provision", protocolstate.ServerReady)
	fixture.FailGameHealth(t)

	recovery := referenceSubmission{"server.recover", "recover-1", runtime.ManagementReferenceRecoverRequest(t)}
	id := h.runSubmission(t, recovery, protocolstate.ServerReady)
	if restarts := fixture.CapabilityCounts(t)["execution.unit.restart"]; restarts != 1 {
		t.Fatalf("restart sent %d times, want 1", restarts)
	}
	before := fixture.CapabilityCounts(t)
	replay := h.send(t, recovery)
	if location := replay.Header().Get("Location"); replay.Code >= http.StatusBadRequest || location != "/v1/operations/"+id {
		t.Fatalf("replay = HTTP %d at %q, want operation %s", replay.Code, location, id)
	}
	if after := fixture.CapabilityCounts(t); after["execution.unit.restart"] != before["execution.unit.restart"] {
		t.Fatalf("a replay restarted the unit: %v -> %v", before, after)
	}
}

// TestManagementRefusesRecoveryWithoutPermission keeps server.recover behind
// its own scope.
func TestManagementRefusesRecoveryWithoutPermission(t *testing.T) {
	fixture := runtime.NewManagementReferenceFixture(t)
	h := serveReferenceHTTP(t, fixture.OpenRecoverable(t))
	h.issueKey(t, referenceLifecyclePermissions)
	h.run(t, "server.define", protocolstate.ServerUnprovisioned)
	response := h.send(t, referenceSubmission{"server.recover", "recover-1", runtime.ManagementReferenceRecoverRequest(t)})
	if response.Code != http.StatusForbidden {
		t.Fatalf("submit = HTTP %d %s, want 403", response.Code, response.Body)
	}
	assertNoReferenceAcceptance(t, h.controller)
}
