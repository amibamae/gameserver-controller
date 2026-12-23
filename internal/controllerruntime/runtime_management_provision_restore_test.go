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
	h.issueKey(t, wakeReferencePermissions)
	backupID := destroyReferenceServerAfterBackup(t, h)
	asleep := readReferenceServer(t, h)
	if asleep.State != protocolstate.ServerDestroyed || len(asleep.Instance) != 0 {
		t.Fatalf("server before the wake = %s at %s, want destroyed without an instance", asleep.State, asleep.Instance)
	}

	wrong := referenceSubmission{"server.provision", "wake-wrong-backup", runtime.ManagementReferenceWakeRequest(t, "unknown-backup")}
	assertReferenceProblem(t, h.send(t, wrong), http.StatusConflict, "core.operation.conflict")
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
	id := backupStoppedReferenceServer(t, h)
	destroyReferenceServerWithBackup(t, h, id)
	return id
}

func backupStoppedReferenceServer(t *testing.T, h *referenceHTTP) string {
	t.Helper()
	h.run(t, "server.define", protocolstate.ServerUnprovisioned)
	h.run(t, "server.provision", protocolstate.ServerReady)
	h.run(t, "server.stop", protocolstate.ServerStopped)
	return h.run(t, "server.backup", protocolstate.ServerStopped)
}

func destroyReferenceServerWithBackup(t *testing.T, h *referenceHTTP, backupID string) {
	t.Helper()
	h.runSubmission(t, approvedReferenceDestroy(t, h, backupID), protocolstate.ServerDestroyed)
}

// approvedReferenceDestroy grants the exact destroy and returns its request.
func approvedReferenceDestroy(t *testing.T, h *referenceHTTP, backupID string) referenceSubmission {
	t.Helper()
	approvalID := grantReferencePlanApproval(t, h.controller, "server.destroy", backupID, runtime.ManagementReferenceStorage)
	return referenceSubmission{"server.destroy", "reference-server.destroy", runtime.ManagementReferenceDestroyRequest(t, backupID, approvalID)}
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

// wakeReferencePermissions are the key scopes the wake tests use: the
// lifecycle, the backup and the destroy that precede a wake.
var wakeReferencePermissions = append(slices.Clone(referenceLifecyclePermissions), "server.backup", "storage.backup.write", "server.destroy")

// openDestroyedReferenceHTTP serves a controller whose reference server was
// backed up and destroyed, and returns the backup ID and the restart text.
func openDestroyedReferenceHTTP(t *testing.T, fixture runtime.ManagementReferenceFixture, optedIn bool) (*referenceHTTP, string, string) {
	t.Helper()
	open := fixture.OpenFullLifecycle
	if optedIn {
		open = fixture.OpenWakeable
	}
	controller, text := open(t)
	h := serveReferenceHTTP(t, controller)
	h.issueKey(t, wakeReferencePermissions)
	return h, destroyReferenceServerAfterBackup(t, h), text
}

// TestManagementKeepsTheShippedDefaultRefusal sends the same wake to a
// controller with the shipped default, provision_from_backup unset. It is
// refused at planning before any operation or adapter call, and the server
// stays destroyed.
func TestManagementKeepsTheShippedDefaultRefusal(t *testing.T) {
	fixture := runtime.NewManagementReferenceFixture(t)
	h, backupID, _ := openDestroyedReferenceHTTP(t, fixture, false)
	before := fixture.CallCounts(t)

	response := h.send(t, referenceSubmission{"server.provision", "wake-default", runtime.ManagementReferenceWakeRequest(t, backupID)})
	// Planning refusals answer HTTP 500 without a protocol error, as for every
	// operation today; the exact refusal is pinned by
	// TestReferenceControllerRefusesToReprovisionADestroyedServer.
	if response.Code != http.StatusInternalServerError || response.Header().Get("Location") != "" {
		t.Fatalf("wake with the default = HTTP %d %s, want the planning refusal", response.Code, response.Body)
	}
	assertNoReferenceAcceptance(t, h.controller)
	if calls := fixture.CallCounts(t); !reflect.DeepEqual(calls, before) {
		t.Fatalf("refused wake called adapters: %v -> %v", before, calls)
	}
	if server := readReferenceServer(t, h); server.State != protocolstate.ServerDestroyed || len(server.Instance) != 0 {
		t.Fatalf("server after the refused wake = %+v, want destroyed without an instance", server)
	}
}

// TestManagementNeverStartsAWakeFromBadEvidence spoils the stored backup
// after it was verified. The wake fails before any VM exists, Paper is
// never created, and the server stays destroyed.
func TestManagementNeverStartsAWakeFromBadEvidence(t *testing.T) {
	for _, how := range []string{"corrupt", "missing", "version"} {
		t.Run(how, func(t *testing.T) {
			fixture := runtime.NewManagementReferenceFixture(t)
			h, backupID, _ := openDestroyedReferenceHTTP(t, fixture, true)
			fixture.SpoilStoredBackup(t, how)
			before := fixture.CapabilityCounts(t)

			id := acceptedProvisionID(t, h.send(t, referenceSubmission{"server.provision", "wake-" + how, runtime.ManagementReferenceWakeRequest(t, backupID)}))
			failed := runtime.WaitManagementReferenceOperationState(t, h.ctx, h.controller, id, protocolstate.OperationFailed)
			if code := referenceProtocolErrorCode(t, failed.Error); code != "core.adapter.invocation_failed" {
				t.Errorf("spoiled wake failed with %q, want core.adapter.invocation_failed", code)
			}
			calls := fixture.CapabilityCounts(t)
			if calls["storage.object.get"] != before["storage.object.get"]+1 {
				t.Errorf("spoiled wake read the backup %d times, want once", calls["storage.object.get"]-before["storage.object.get"])
			}
			for _, capability := range []string{"hosting.instance.create", "game.restore", "execution.unit.create", "execution.unit.start"} {
				if calls[capability] != before[capability] {
					t.Errorf("spoiled wake called %s: %d -> %d", capability, before[capability], calls[capability])
				}
			}
			if server := readReferenceServer(t, h); server.State != protocolstate.ServerDestroyed || len(server.Instance) != 0 {
				t.Fatalf("server after the spoiled wake = %+v, want destroyed without an instance", server)
			}
		})
	}
}

// TestManagementReconcilesALostWakeCreate loses the provider's create reply
// after the VM exists and restarts the controller. Replaying the same
// request returns the original operation, which finds that VM and becomes
// ready with the restored world and one create.
func TestManagementReconcilesALostWakeCreate(t *testing.T) {
	fixture := runtime.NewManagementReferenceFixture(t)
	h, backupID, text := openDestroyedReferenceHTTP(t, fixture, true)
	before := fixture.CapabilityCounts(t)
	wake := referenceSubmission{"server.provision", "wake-lost-create", runtime.ManagementReferenceWakeRequest(t, backupID)}

	fixture.HoldReply(t, "hosting.instance.create")
	wakeID := acceptedProvisionID(t, h.send(t, wake))
	fixture.WaitHeldReply(t, h.ctx)
	h.close(t)
	fixture.ReleaseHeldReply(t)

	after := serveReferenceHTTP(t, fixture.Reopen(t, text))
	after.secret = h.secret
	if id := acceptedProvisionID(t, after.send(t, wake)); id != wakeID {
		t.Fatalf("replayed wake = %q, want the original operation %q", id, wakeID)
	}
	runtime.WaitManagementReferenceOperation(t, after.ctx, after.controller, wakeID)
	calls := fixture.CapabilityCounts(t)
	for _, capability := range []string{"game.restore", "execution.unit.start"} {
		if calls[capability] != before[capability]+1 {
			t.Errorf("reconciled wake called %s %d times, want once", capability, calls[capability]-before[capability])
		}
	}
	if created := calls["hosting.instance.create"] - before["hosting.instance.create"]; created != 1 {
		t.Fatalf("lost wake create sent %d creates, want 1", created)
	}
	if found := calls["hosting.instance.find_by_resource_key"] - before["hosting.instance.find_by_resource_key"]; found != 1 {
		t.Fatalf("lost wake create looked up %d times, want 1", found)
	}
	if server := readReferenceServer(t, after); server.State != protocolstate.ServerReady || server.LastOperation != wakeID {
		t.Fatalf("server after the reconciled wake = %+v, want ready by %s", server, wakeID)
	}
	fixture.AssertRestoredWorld(t)
}

// referenceProtocolErrorCode is the code of a recorded protocol error.
func referenceProtocolErrorCode(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var problem struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(raw, &problem); err != nil {
		t.Fatalf("operation error %s: %v", raw, err)
	}
	return problem.Code
}
