package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/authkey"
	"github.com/amibamae/gameserver-controller/internal/controllerruntime"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const (
	lostReplayUnauthorized = "{\"type\":\"about:blank\",\"title\":\"Unauthorized\",\"status\":401}\n"
	lostReplayForbidden    = "{\"type\":\"about:blank\",\"title\":\"Forbidden\",\"status\":403,\"protocol_error\":{\"code\":\"core.authorization.denied\",\"category\":\"authorization\",\"message\":\"The caller is not authorized for this operation.\",\"retryable\":false}}\n"
)

// TestLostAcceptanceReplayIsDeniedAfterAuthorizationChanges covers protocol
// stabilization follow-up 2, denial after authorization changes: a client
// whose server.define acceptance response was lost retries after the
// controller restarts, but the actor's authorization changed in between. A
// retry with the revoked submitting key gets the generic 401, and a retry by
// the same actor holding only server.inspect gets 403. Neither response has a
// Location or reveals the original operation, no operation or server is
// added, and the original operation still completes under its actor.
func TestLostAcceptanceReplayIsDeniedAfterAuthorizationChanges(t *testing.T) {
	value, path := servingConfig(t)
	submitter := issueTestKey(t, value.Controller.StateStore.Path)
	location := loseDefineAcceptance(t, value, path, submitter.Secret)
	operationID := strings.TrimPrefix(location, "/v1/operations/")
	narrowed := revokeAndIssueInspectOnlyKey(t, value.Controller.StateStore.Path, submitter.ID)
	controller, handler := buildDefineReplayController(t, value, path)
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	client := server.Client()
	client.Timeout = 5 * time.Second
	serversBefore, err := controller.Store.ListLogicalServers()
	if err != nil {
		t.Fatal(err)
	}

	assertLostReplayDenied(t, client, deniedLostReplay{
		base: server.URL, secret: submitter.Secret, operationID: operationID,
		status: http.StatusUnauthorized, body: lostReplayUnauthorized,
	})
	assertLostReplayDenied(t, client, deniedLostReplay{
		base: server.URL, secret: narrowed.Secret, operationID: operationID,
		status: http.StatusForbidden, body: lostReplayForbidden,
	})
	assertOnlyOriginalOperation(t, controller, operationID, submitter.ActorID, serversBefore)

	controller.StartRunner(context.Background(), nil)
	operation := pollUntilSucceeded(t, client, server.URL+location, narrowed.Secret)
	if operation.OperationID != operationID || operation.ActorID != submitter.ActorID {
		t.Fatalf("original operation = %q by %q, want %q by %q", operation.OperationID, operation.ActorID, operationID, submitter.ActorID)
	}
}

// revokeAndIssueInspectOnlyKey revokes the submitting key and issues the same
// actor a key that may only inspect server-1, so it can no longer define it.
func revokeAndIssueInspectOnlyKey(t *testing.T, databasePath, submitterID string) authkey.IssuedKey {
	t.Helper()
	var narrowed authkey.IssuedKey
	withRestartKeyManager(t, databasePath, func(manager *authkey.Manager) {
		now := time.Now().UTC()
		if err := manager.Revoke(submitterID, "operator-security", now); err != nil {
			t.Fatalf("revoke the submitting key: %v", err)
		}
		issued, err := manager.Issue(authkey.IssueRequest{
			ActorID: "automation", Audience: "controller-test",
			Scopes:    []authkey.Scope{{Permission: "server.inspect", Environment: "staging", Resource: "server-1"}},
			CreatedBy: "test", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		})
		if err != nil {
			t.Fatalf("issue the inspect-only key: %v", err)
		}
		narrowed = issued
	})
	return narrowed
}

type deniedLostReplay struct {
	base, secret, operationID string
	status                    int
	body                      string
}

// assertLostReplayDenied retries the lost definition with the identical body
// and Idempotency-Key and requires the exact denial, with no Location and no
// trace of the original operation.
func assertLostReplayDenied(t *testing.T, client *http.Client, want deniedLostReplay) {
	t.Helper()
	response, err := postReplayDefinition(t, client, want.base, want.secret, restartDefinition)
	if err != nil {
		t.Fatal(err)
	}
	defer closeReplayBody(t, response)
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	location := response.Header.Get("Location")
	if response.StatusCode != want.status || location != "" || string(body) != want.body {
		t.Fatalf("denied replay = HTTP %d Location %q body %q, want HTTP %d without a Location and body %q", response.StatusCode, location, body, want.status, want.body)
	}
	if strings.Contains(string(body), want.operationID) {
		t.Fatalf("denied replay revealed the original operation %q: %s", want.operationID, body)
	}
}

// assertOnlyOriginalOperation requires that the denied replays stored nothing:
// the original operation is the only one, still pending under its actor, and
// the logical servers are exactly as they were before the replays.
func assertOnlyOriginalOperation(t *testing.T, controller *controllerruntime.Runtime, operationID, actorID string, serversBefore []store.StoredLogicalServer) {
	t.Helper()
	operations, err := controller.Store.ListRecoverableOperations()
	if err != nil || len(operations) != 1 {
		t.Fatalf("operations after denied replays = %d, %v; want only the original", len(operations), err)
	}
	original := operations[0].Record
	if original.OperationID != operationID || original.ActorID != actorID || original.Status != protocolstate.OperationPending {
		t.Fatalf("stored operation = %q by %q, %q; want pending %q by %q", original.OperationID, original.ActorID, original.Status, operationID, actorID)
	}
	servers, err := controller.Store.ListLogicalServers()
	if err != nil || !reflect.DeepEqual(servers, serversBefore) {
		t.Fatalf("logical servers after denied replays = %d, %v; want the %d unchanged servers from before", len(servers), err, len(serversBefore))
	}
}
