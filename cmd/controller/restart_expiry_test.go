package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/authkey"
	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/controllerruntime"
	"github.com/amibamae/gameserver-controller/internal/managementapi"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// Requirements (protocol/conformance/requirements.md):
//   - client session expiry alone does not cancel or pause an already
//     accepted durable operation; reauthorization still applies to new
//     requests (vector operation-survives-client-session-expiry.json);
//   - controller restart preserves non-terminal operations;
//   - a client can poll operation state after a disconnect.
//
// This test uses the production composition: controllerruntime.Build and
// managementHandler accept server.define over HTTP, and the controller stops
// before its runner touches the operation. The submitting key is then
// revoked. The controller is started again through serve, which recovers the
// operation and runs it. server.define has no adapter steps, so this is
// running-controller evidence for define only, with no provider calls.

const restartDefinition = `{"operation_type":"server.define","parameters":{"server_id":"server-1","environment_id":"staging","display_name":"Server 1","hosting_profile":"vultr-small","storage_profile":"wasabi-worlds","game":{"adapter_id":"game.paper","release_channel":"stable"},"execution":{"adapter_id":"execution.systemd","profile":"paper-default"}}}`

func TestAcceptedOperationCompletesAfterRestartWithTheSubmittingKeyRevoked(t *testing.T) {
	value, configPath := servingConfig(t)
	submitter := issueTestKey(t, value.Controller.StateStore.Path)

	location := acceptWithoutRunning(t, value, configPath, submitter.Secret)
	reader := revokeAndIssueReader(t, value.Controller.StateStore.Path, submitter.ID)

	startTestHTTPS(t, value, configPath)
	base := "https://" + value.Controller.ManagementAPI.ListenAddress
	// A new client, as after a disconnect: no connection is shared with the
	// one that submitted.
	client := testHTTPSClient(t, value.Controller.ManagementAPI.TLSCertificate)
	t.Cleanup(client.CloseIdleConnections)

	operation := pollUntilSucceeded(t, client, base+location, reader.Secret)
	if operation.ActorID != "automation" {
		t.Fatalf("operation actor = %q, want the submitting actor %q", operation.ActorID, "automation")
	}
	status, body := get(t, client, base+location, submitter.Secret)
	if status != http.StatusUnauthorized || strings.Contains(body, operation.OperationID) {
		t.Fatalf("revoked key reading the operation = %d %s, want 401 without the operation", status, body)
	}
	if status, body := get(t, client, base+"/v1/servers/server-1", reader.Secret); status != http.StatusOK {
		t.Fatalf("defined server after restart = %d %s, want 200", status, body)
	}
}

func TestAcceptedOperationCompletesAfterRestartWithTheSubmittingKeyExpired(t *testing.T) {
	value, configPath := servingConfig(t)
	// Submit using the real handler's clock seam, then restart with the real
	// clock. This crosses a key's expiry without sleeping or editing its record.
	acceptedAt := time.Now().UTC().Add(-time.Hour)
	submitter, reader := issueRestartExpiryKeys(t, value.Controller.StateStore.Path, acceptedAt)
	location := acceptWithoutRunningWith(t, value, configPath, submitter.Secret, restartHandlerAt(acceptedAt))
	client := startTestHTTPS(t, value, configPath)
	operationURL := "https://" + value.Controller.ManagementAPI.ListenAddress + location

	operation := pollUntilSucceeded(t, client, operationURL, reader.Secret)
	if operation.OperationID != strings.TrimPrefix(location, "/v1/operations/") || operation.ActorID != submitter.ActorID {
		t.Fatalf("recovered operation = %q by %q, want %s by %q", operation.OperationID, operation.ActorID, location, submitter.ActorID)
	}
	status, body := get(t, client, operationURL, submitter.Secret)
	const unauthorized = "{\"type\":\"about:blank\",\"title\":\"Unauthorized\",\"status\":401}\n"
	if status != http.StatusUnauthorized || body != unauthorized {
		t.Fatalf("expired key returned HTTP %d, want the generic 401 problem", status)
	}
}

func restartHandlerAt(now time.Time) func(*controllerruntime.Runtime, config.ManagementAPI) (http.Handler, error) {
	return func(runtime *controllerruntime.Runtime, management config.ManagementAPI) (http.Handler, error) {
		manager, err := authkey.NewManager(runtime.Store)
		if err != nil {
			return nil, err
		}
		return managementapi.NewAPIHandler(managementapi.Config{
			Store: runtime.Store, Controller: runtime, Authenticator: manager,
			Audience: management.Audience, ProtocolVersion: runtime.Schemas.ProtocolVersion(),
			Clock: func() time.Time { return now },
		})
	}
}

// acceptWithoutRunning builds the runtime and management handler as serve
// does, submits the definition, and closes the runtime without starting its
// runner, so the accepted operation is left pending in the store. It returns
// the operation's Location.
func acceptWithoutRunning(t *testing.T, value config.Config, configPath, secret string) string {
	t.Helper()
	return acceptWithoutRunningWith(t, value, configPath, secret, managementHandler)
}

func acceptWithoutRunningWith(t *testing.T, value config.Config, configPath, secret string, makeHandler func(*controllerruntime.Runtime, config.ManagementAPI) (http.Handler, error)) string {
	t.Helper()
	runtime, err := controllerruntime.Build(context.Background(), value, configPath, controllerruntime.Options{
		CredentialDirectory: os.Getenv("CREDENTIALS_DIRECTORY"), ControllerVersion: buildIdentity,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := runtime.Close(); err != nil {
			t.Errorf("close the submission runtime: %v", err)
		}
	}()
	handler, err := makeHandler(runtime, value.Controller.ManagementAPI)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/v1/servers", strings.NewReader(restartDefinition))
	request.Header.Set("Authorization", "Bearer "+secret)
	request.Header.Set("Idempotency-Key", "define-before-restart")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	location := response.Header().Get("Location")
	if response.Code != http.StatusAccepted || !strings.HasPrefix(location, "/v1/operations/") {
		t.Fatalf("define = %d %s, Location %q", response.Code, response.Body, location)
	}
	stored, err := runtime.Store.GetOperation(strings.TrimPrefix(location, "/v1/operations/"))
	if err != nil || stored.Record.Status != "pending" {
		t.Fatalf("accepted operation before the restart = %q, %v; want pending", stored.Record.Status, err)
	}
	return location
}

// revokeAndIssueReader revokes the submitting key and issues a key for
// another actor that may only inspect server-1.
func revokeAndIssueReader(t *testing.T, databasePath, submitterID string) authkey.IssuedKey {
	t.Helper()
	var reader authkey.IssuedKey
	withRestartKeyManager(t, databasePath, func(manager *authkey.Manager) {
		now := time.Now().UTC()
		if err := manager.Revoke(submitterID, "operator-security", now); err != nil {
			t.Fatalf("revoke the submitting key: %v", err)
		}
		reader = issueRestartReader(t, manager, now)
	})
	return reader
}

func issueRestartExpiryKeys(t *testing.T, databasePath string, acceptedAt time.Time) (submitter, reader authkey.IssuedKey) {
	t.Helper()
	withRestartKeyManager(t, databasePath, func(manager *authkey.Manager) {
		issued, err := manager.Issue(authkey.IssueRequest{
			ActorID: "automation", Audience: "controller-test",
			Scopes: []authkey.Scope{
				{Permission: "server.define", Environment: "staging", Resource: "server-1"},
				{Permission: "server.inspect", Environment: "staging", Resource: "server-1"},
			},
			CreatedBy: "test", CreatedAt: acceptedAt.Add(-time.Minute), ExpiresAt: acceptedAt.Add(time.Minute),
		})
		if err != nil {
			t.Fatal(err)
		}
		submitter = issued
		reader = issueRestartReader(t, manager, time.Now().UTC())
	})
	return submitter, reader
}

func withRestartKeyManager(t *testing.T, databasePath string, configure func(*authkey.Manager)) {
	t.Helper()
	database, err := store.OpenBolt(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := database.Close(); err != nil {
			t.Errorf("close the store: %v", err)
		}
	}()
	manager, err := authkey.NewManager(database)
	if err != nil {
		t.Fatal(err)
	}
	configure(manager)
}

func issueRestartReader(t *testing.T, manager *authkey.Manager, now time.Time) authkey.IssuedKey {
	t.Helper()
	reader, err := manager.Issue(authkey.IssueRequest{
		ActorID: "auditor", Audience: "controller-test",
		Scopes:    []authkey.Scope{{Permission: "server.inspect", Environment: "staging", Resource: "server-1"}},
		CreatedBy: "test", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	return reader
}

type polledOperation struct {
	OperationID string `json:"operation_id"`
	Status      string `json:"status"`
	ActorID     string `json:"actor_id"`
}

func pollUntilSucceeded(t *testing.T, client *http.Client, url, secret string) polledOperation {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		status, body := get(t, client, url, secret)
		var operation polledOperation
		decodeErr := json.Unmarshal([]byte(body), &operation)
		if status == http.StatusOK && decodeErr == nil && operation.Status == "succeeded" {
			return operation
		}
		if time.Now().After(deadline) {
			t.Fatalf("recovered operation did not succeed: HTTP %d %s", status, body)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// get returns the status and body of one authenticated GET. A request that
// cannot reach the listener yet reports status 0, so callers keep polling.
func get(t *testing.T, client *http.Client, url, secret string) (int, string) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+secret)
	response, err := client.Do(request)
	if err != nil {
		return 0, err.Error()
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return response.StatusCode, "<unreadable body: " + err.Error() + ">"
	}
	return response.StatusCode, string(body)
}
