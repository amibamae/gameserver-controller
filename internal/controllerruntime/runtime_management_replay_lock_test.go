package controllerruntime_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	runtime "github.com/amibamae/gameserver-controller/internal/controllerruntime"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// TestManagementProvisionReplayWhileItHoldsTheLock covers a client that lost
// the 202 reply to server.provision while the operation is still pending
// and owns the server lock. Resending the identical request with the same
// key, or the same request with only another deadline, returns the original
// operation without dispatching anything. The same request under a new key
// is a new, conflicting request and is refused with core.operation.conflict.
func TestManagementProvisionReplayWhileItHoldsTheLock(t *testing.T) {
	fixture := runtime.NewManagementReferenceFixture(t)
	defining := startReferenceHTTP(t, fixture)
	defining.run(t, "server.define", protocolstate.ServerUnprovisioned)
	secret := defining.secret
	defining.close(t)
	before := fixture.CallCounts(t)

	h := serveReferenceHTTPWithoutRunner(t, fixture.Open(t, false))
	h.secret = secret
	original := standardReferenceSubmission(t, "server.provision")
	id := acceptedReferenceOperation(t, h.send(t, original))
	stored := heldReferenceProvision(t, h, id)

	otherDeadline := original
	otherDeadline.body = withReferenceDeadline(t, original.body, time.Now().Add(time.Hour))
	for _, replay := range []referenceSubmission{original, otherDeadline} {
		response := h.send(t, replay)
		if got := acceptedReferenceOperation(t, response); got != id {
			t.Fatalf("replay returned operation %s, want original %s", got, id)
		}
		var record store.OperationRecord
		if err := json.Unmarshal(response.Body.Bytes(), &record); err != nil || !reflect.DeepEqual(record, stored.Record) {
			t.Fatalf("replay body = %s, want the stored original record", response.Body)
		}
	}

	fresh := original
	fresh.key = "reference-server.provision-second"
	assertReferenceProblem(t, h.send(t, fresh), http.StatusConflict, "core.operation.conflict")
	if after := heldReferenceProvision(t, h, id); !reflect.DeepEqual(after, stored) {
		t.Fatal("replays or the refused request changed the original operation")
	}
	if got := fixture.CallCounts(t); !maps.Equal(got, before) {
		t.Fatalf("adapter calls changed from %v to %v before the operation ran", before, got)
	}

	h.controller.StartRunner(h.ctx, nil)
	finished := runtime.WaitManagementReferenceOperation(t, h.ctx, h.controller, id)
	if finished.Status != protocolstate.OperationSucceeded {
		t.Fatalf("original provision finished %s, want succeeded", finished.Status)
	}
	for _, step := range finished.Steps {
		if step.StepID == "create-instance" && step.Attempt != 1 {
			t.Fatalf("create-instance attempts = %d, want exactly one", step.Attempt)
		}
	}
}

// acceptedReferenceOperation returns the operation ID of a 202 response and
// checks that its Location names the same operation.
func acceptedReferenceOperation(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	var record store.OperationRecord
	if err := json.Unmarshal(response.Body.Bytes(), &record); err != nil || response.Code != http.StatusAccepted {
		t.Fatalf("submit = HTTP %d %s, want 202 with an operation", response.Code, response.Body)
	}
	location := response.Header().Get("Location")
	if id, ok := strings.CutPrefix(location, "/v1/operations/"); !ok || id != record.OperationID {
		t.Fatalf("Location = %q for operation %q", location, record.OperationID)
	}
	return record.OperationID
}

// heldReferenceProvision returns the stored operation after checking that it
// is still pending and owns the reference server's lock.
func heldReferenceProvision(t *testing.T, h *referenceHTTP, id string) store.StoredOperation {
	t.Helper()
	operation, err := h.controller.Store.GetOperation(id)
	if err != nil || operation.Record.Status != protocolstate.OperationPending {
		t.Fatalf("original operation = %s, %v; want pending", operation.Record.Status, err)
	}
	scope := store.LogicalServerLockScope(runtime.ManagementReferenceEnvironment, runtime.ManagementReferenceServer)
	lock, err := h.controller.Store.GetResourceLock(scope)
	if err != nil || lock.OperationID != id {
		t.Fatalf("server lock owner = %q, %v; want %s", lock.OperationID, err, id)
	}
	return operation
}

// withReferenceDeadline returns body with its deadline set to deadline.
func withReferenceDeadline(t *testing.T, body json.RawMessage, deadline time.Time) json.RawMessage {
	t.Helper()
	var request map[string]any
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatal(err)
	}
	request["deadline"] = deadline.UTC().Format(time.RFC3339)
	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}
