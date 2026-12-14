package controllerruntime_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	runtime "github.com/amibamae/gameserver-controller/internal/controllerruntime"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

// TestManagementProvisionReplayReconcilesLostCreate covers the controller
// side of a shared cold wake: two callers submit the same request and key.
// The provider applies the create, loses its reply, and the restarted
// controller finds that exact VM without dispatching another create.
func TestManagementProvisionReplayReconcilesLostCreate(t *testing.T) {
	fixture, controller := runtime.OpenManagementReferenceWithHeldCreate(t)
	before := serveReferenceHTTP(t, controller)
	before.issueKey(t, referenceLifecyclePermissions)
	before.run(t, "server.define", protocolstate.ServerUnprovisioned)
	submission := standardReferenceSubmission(t, "server.provision")

	operationID := submitConcurrentProvision(t, before, submission)
	providerKey := fixture.AssertHeldCreate(t, before.ctx, controller, operationID)
	before.close(t)

	after := openReferenceHTTP(t, fixture, false)
	after.secret = before.secret
	if id := acceptedProvisionID(t, after.send(t, submission)); id != operationID {
		t.Fatalf("replayed provision = %q, want original operation %q", id, operationID)
	}
	completed := runtime.WaitManagementReferenceOperation(t, after.ctx, after.controller, operationID)
	fixture.AssertReconciledCreate(t, after.controller, completed, providerKey)
	assertNoReferenceAcceptance(t, after.controller)
}

func submitConcurrentProvision(t *testing.T, h *referenceHTTP, submission referenceSubmission) string {
	t.Helper()
	start := make(chan struct{})
	responses := make(chan *httptest.ResponseRecorder, 2)
	for range cap(responses) {
		go func() {
			<-start
			responses <- h.send(t, submission)
		}()
	}
	close(start)
	first, second := <-responses, <-responses
	id := acceptedProvisionID(t, first)
	if duplicateID := acceptedProvisionID(t, second); duplicateID != id {
		t.Fatalf("concurrent provision = %q and %q, want one durable operation", id, duplicateID)
	}
	return id
}

func acceptedProvisionID(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	location := response.Header().Get("Location")
	id, ok := strings.CutPrefix(location, "/v1/operations/")
	if response.Code != http.StatusAccepted || !ok || id == "" {
		t.Fatalf("provision submit = HTTP %d, Location %q, body %s", response.Code, location, response.Body)
	}
	return id
}
