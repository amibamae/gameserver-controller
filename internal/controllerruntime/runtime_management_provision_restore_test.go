package controllerruntime_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	runtime "github.com/amibamae/gameserver-controller/internal/controllerruntime"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

// TestManagementWakesADestroyedServerFromItsBackup drives the public API a
// wake client uses: server.provision names the exact backup, GET observes the
// durable ready state, and a replay after a restart starts no second VM.
func TestManagementWakesADestroyedServerFromItsBackup(t *testing.T) {
	fixture := runtime.NewManagementReferenceFixture(t)
	controller, text := fixture.OpenWakeable(t)
	h := serveReferenceHTTP(t, controller)
	h.issueKey(t, append(slices.Clone(referenceLifecyclePermissions), "server.backup", "storage.backup.write", "server.destroy"))
	backupID := destroyReferenceServerAfterBackup(t, h)
	asleep := readReferenceServer(t, h)
	if asleep.State != protocolstate.ServerDestroyed || len(asleep.Instance) != 0 {
		t.Fatalf("server before the wake = %s at %s, want destroyed without an instance", asleep.State, asleep.Instance)
	}

	wrong := referenceSubmission{"server.provision", "wake-wrong-backup", runtime.ManagementReferenceWakeRequest(t, "unknown-backup")}
	if response := h.send(t, wrong); response.Code < http.StatusBadRequest || response.Header().Get("Location") != "" {
		t.Fatalf("wake from an unknown backup = HTTP %d %s, want a refusal", response.Code, response.Body)
	}
	assertNoReferenceAcceptance(t, h.controller)

	wake := referenceSubmission{"server.provision", "wake-1", runtime.ManagementReferenceWakeRequest(t, backupID)}
	wakeID := h.runSubmission(t, wake, protocolstate.ServerReady)
	awake := readReferenceServer(t, h)
	if awake.State != protocolstate.ServerReady || awake.GenerationStatus != "known" || awake.Generation == asleep.Generation ||
		len(awake.Instance) == 0 || awake.LastOperation != wakeID {
		t.Fatalf("server after the wake = %+v, want ready on a new instance and generation by operation %s", awake, wakeID)
	}
	fixture.AssertRestoredWorld(t)

	h.close(t)
	before := fixture.CallCounts(t)
	after := serveReferenceHTTP(t, fixture.Reopen(t, text))
	after.secret = h.secret
	if id := acceptedProvisionID(t, after.send(t, wake)); id != wakeID {
		t.Fatalf("replayed wake = %q, want the original operation %q", id, wakeID)
	}
	if calls := fixture.CallCounts(t); !reflect.DeepEqual(calls, before) {
		t.Fatalf("replayed wake called adapters: %v -> %v", before, calls)
	}
	stop := standardReferenceSubmission(t, "server.stop")
	stop.key += "-after-wake"
	after.runSubmission(t, stop, protocolstate.ServerStopped)
}

// destroyReferenceServerAfterBackup leaves the reference server destroyed
// after one verified offline backup, and returns that backup's ID.
func destroyReferenceServerAfterBackup(t *testing.T, h *referenceHTTP) string {
	t.Helper()
	h.run(t, "server.define", protocolstate.ServerUnprovisioned)
	h.run(t, "server.provision", protocolstate.ServerReady)
	h.run(t, "server.stop", protocolstate.ServerStopped)
	backupID := h.run(t, "server.backup", protocolstate.ServerStopped)
	approvalID := grantReferencePlanApproval(t, h.controller, "server.destroy", backupID, runtime.ManagementReferenceStorage)
	h.runSubmission(t, referenceSubmission{"server.destroy", "reference-server.destroy",
		runtime.ManagementReferenceDestroyRequest(t, backupID, approvalID)}, protocolstate.ServerDestroyed)
	return backupID
}

type referenceServerView struct {
	State            protocolstate.ServerState `json:"lifecycle_state"`
	Generation       string                    `json:"data_generation_id"`
	GenerationStatus string                    `json:"data_generation_status"`
	Instance         json.RawMessage           `json:"instance_ref"`
	LastOperation    string                    `json:"last_operation_id"`
}

// readReferenceServer reads the server the way a wake client polls it.
func readReferenceServer(t *testing.T, h *referenceHTTP) referenceServerView {
	t.Helper()
	request := httptest.NewRequestWithContext(h.ctx, http.MethodGet, "https://controller.test/v1/servers/"+runtime.ManagementReferenceServer, nil)
	request.Header.Set("Authorization", "Bearer "+h.secret)
	response := httptest.NewRecorder()
	h.handler.ServeHTTP(response, request)
	var view referenceServerView
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &view) != nil {
		t.Fatalf("GET server = HTTP %d %s", response.Code, response.Body)
	}
	return view
}
