package controllerruntime_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	runtime "github.com/amibamae/gameserver-controller/internal/controllerruntime"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

// TestManagementSharesOneWakeBetweenTwoJoins sends two wakes for the same
// destroyed server at once, with different Idempotency-Keys, as two lobby
// joins that did not agree on a key would. The per-server lock admits one:
// the other is refused, and one VM is created and restored. A third join
// after the wake is refused as well.
func TestManagementSharesOneWakeBetweenTwoJoins(t *testing.T) {
	fixture := runtime.NewManagementReferenceFixture(t)
	h, backupID, _ := openDestroyedReferenceHTTP(t, fixture, true)
	before := fixture.CapabilityCounts(t)
	body := runtime.ManagementReferenceWakeRequest(t, backupID)

	responses := submitAtOnce(t, h, referenceSubmission{"server.provision", "join-a", body}, referenceSubmission{"server.provision", "join-b", body})
	accepted, refused := splitWakeResponses(t, responses)
	assertReferenceProblem(t, refused, http.StatusConflict, "core.operation.conflict")
	wakeID := acceptedProvisionID(t, accepted)
	runtime.WaitManagementReferenceOperation(t, h.ctx, h.controller, wakeID)

	third := h.send(t, referenceSubmission{"server.provision", "join-c", body})
	assertReferenceProblem(t, third, http.StatusConflict, "core.operation.conflict")
	assertWakeCalls(t, fixture, before, map[string]int{"hosting.instance.create": 1, "game.restore": 1, "execution.unit.start": 1})
	if server := readReferenceServer(t, h); server.State != protocolstate.ServerReady || server.LastOperation != wakeID {
		t.Fatalf("server after two joins = %+v, want ready by the one wake %s", server, wakeID)
	}
	fixture.AssertRestoredWorld(t)
}

// TestManagementRefusesASecondJoinWhileTheBackupIsRead holds the backup read,
// when the server is still destroyed and no VM exists. A second join with
// another key is refused there too. When the held read fails, the wake ends
// without a VM and releases the server, and a new join wakes it with one
// create.
func TestManagementRefusesASecondJoinWhileTheBackupIsRead(t *testing.T) {
	fixture := runtime.NewManagementReferenceFixture(t)
	h, backupID, _ := openDestroyedReferenceHTTP(t, fixture, true)
	before := fixture.CapabilityCounts(t)
	body := runtime.ManagementReferenceWakeRequest(t, backupID)

	fixture.HoldReply(t, "storage.object.get")
	firstID := acceptedProvisionID(t, h.send(t, referenceSubmission{"server.provision", "join-a", body}))
	fixture.WaitHeldReply(t, h.ctx)
	if server := readReferenceServer(t, h); server.State != protocolstate.ServerDestroyed || len(server.Instance) != 0 {
		t.Fatalf("server while the backup is read = %+v, want destroyed without an instance", server)
	}
	second := h.send(t, referenceSubmission{"server.provision", "join-b", body})
	assertReferenceProblem(t, second, http.StatusConflict, "core.operation.conflict")

	fixture.ReleaseHeldReply(t)
	runtime.WaitManagementReferenceOperationState(t, h.ctx, h.controller, firstID, protocolstate.OperationFailed)
	assertWakeCalls(t, fixture, before, map[string]int{"hosting.instance.create": 0, "game.restore": 0, "execution.unit.start": 0})
	assertNoReferenceAcceptance(t, h.controller)

	h.runSubmission(t, referenceSubmission{"server.provision", "join-c", body}, protocolstate.ServerReady)
	assertWakeCalls(t, fixture, before, map[string]int{"hosting.instance.create": 1, "game.restore": 1, "execution.unit.start": 1})
	fixture.AssertRestoredWorld(t)
}

// submitAtOnce sends every submission concurrently and returns the responses
// in the order given.
func submitAtOnce(t *testing.T, h *referenceHTTP, submissions ...referenceSubmission) []*httptest.ResponseRecorder {
	t.Helper()
	start := make(chan struct{})
	results := make([]chan *httptest.ResponseRecorder, len(submissions))
	for i, submission := range submissions {
		results[i] = make(chan *httptest.ResponseRecorder, 1)
		go func() {
			<-start
			results[i] <- h.send(t, submission)
		}()
	}
	close(start)
	responses := make([]*httptest.ResponseRecorder, len(submissions))
	for i := range results {
		responses[i] = <-results[i]
	}
	return responses
}

// splitWakeResponses returns the one accepted and the one other response of
// two concurrent wakes.
func splitWakeResponses(t *testing.T, responses []*httptest.ResponseRecorder) (accepted, other *httptest.ResponseRecorder) {
	t.Helper()
	if len(responses) != 2 {
		t.Fatalf("got %d responses, want 2", len(responses))
	}
	first, second := responses[0], responses[1]
	if first.Code == http.StatusAccepted && second.Code != http.StatusAccepted {
		return first, second
	}
	if second.Code == http.StatusAccepted && first.Code != http.StatusAccepted {
		return second, first
	}
	t.Fatalf("concurrent wakes = HTTP %d %s and HTTP %d %s, want exactly one accepted", first.Code, first.Body, second.Code, second.Body)
	return nil, nil
}

// assertWakeCalls checks how many times each capability was called since
// before.
func assertWakeCalls(t *testing.T, fixture runtime.ManagementReferenceFixture, before, want map[string]int) {
	t.Helper()
	calls := fixture.CapabilityCounts(t)
	for capability, count := range want {
		if got := calls[capability] - before[capability]; got != count {
			t.Errorf("%s called %d times since the destroy, want %d", capability, got, count)
		}
	}
}
