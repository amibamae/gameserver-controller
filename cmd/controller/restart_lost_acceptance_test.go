package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/controllerruntime"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

const lostDefineKey = "define-with-lost-response"

func TestRunningControllerReplaysDefineAfterLostAcceptanceResponse(t *testing.T) {
	value, path := servingConfig(t)
	submitter := issueTestKey(t, value.Controller.StateStore.Path)
	wantLocation := loseDefineAcceptance(t, value, path, submitter.Secret)
	rotated := issueTestKey(t, value.Controller.StateStore.Path)
	controller, handler := buildDefineReplayController(t, value, path)
	controller.StartRunner(context.Background(), nil)
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	client := server.Client()
	client.Timeout = 5 * time.Second

	replay, err := postReplayDefinition(t, client, server.URL, rotated.Secret, restartDefinition)
	if err != nil {
		t.Fatal(err)
	}
	closeReplayBody(t, replay)
	location := replay.Header.Get("Location")
	if replay.StatusCode != http.StatusAccepted || location != wantLocation {
		t.Fatalf("replay returned HTTP %d Location %q, want HTTP 202 %q", replay.StatusCode, location, wantLocation)
	}
	operation := pollUntilSucceeded(t, client, server.URL+location, rotated.Secret)
	assertChangedDefineReplayConflicts(t, client, server.URL, rotated.Secret)
	servers, err := controller.Store.ListLogicalServers()
	if err != nil || len(servers) != 1 {
		t.Fatalf("logical servers after replay = %d, %v; want one", len(servers), err)
	}
	stored := servers[0].Record
	if stored.LastOperationID != operation.OperationID || operation.ActorID != submitter.ActorID || stored.DisplayName != "Server 1" {
		t.Fatalf("replay changed the original operation or server: operation %q by %q, display name %q", stored.LastOperationID, operation.ActorID, stored.DisplayName)
	}
}

func loseDefineAcceptance(t *testing.T, value config.Config, path, secret string) string {
	t.Helper()
	controller, handler := buildDefineReplayController(t, value, path)
	location := dropDefineAcceptanceResponse(t, handler, secret)
	stored, err := controller.Store.GetOperation(strings.TrimPrefix(location, "/v1/operations/"))
	if err != nil || stored.Record.Status != protocolstate.OperationPending {
		t.Fatalf("operation before restart = %q, %v; want pending", stored.Record.Status, err)
	}
	if err := controller.Close(); err != nil {
		t.Fatal(err)
	}
	return location
}

func dropDefineAcceptanceResponse(t *testing.T, handler http.Handler, secret string) string {
	t.Helper()
	accepted := make(chan *httptest.ResponseRecorder, 1)
	server := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		select {
		case accepted <- response:
		default:
			t.Error("transport repeated the initial request before the deliberate replay")
		}
		// Abort the actual TLS response after the real handler returns.
		panic(http.ErrAbortHandler)
	}))
	defer server.Close()
	client := server.Client()
	client.Timeout = 5 * time.Second

	response, requestErr := postReplayDefinition(t, client, server.URL, secret, restartDefinition)
	if response != nil {
		closeReplayBody(t, response)
	}
	if requestErr == nil || response != nil {
		t.Fatal("client received an acceptance response despite the connection drop")
	}
	var location string
	select {
	case response := <-accepted:
		location = response.Header().Get("Location")
		if response.Code != http.StatusAccepted || !strings.HasPrefix(location, "/v1/operations/") {
			t.Fatalf("dropped response was HTTP %d Location %q, want a durably accepted operation", response.Code, location)
		}
	default:
		t.Fatal("connection was lost before the handler returned a response")
	}
	return location
}

func buildDefineReplayController(t *testing.T, value config.Config, path string) (*controllerruntime.Runtime, http.Handler) {
	t.Helper()
	controller, err := controllerruntime.Build(context.Background(), value, path, controllerruntime.Options{
		CredentialDirectory: os.Getenv("CREDENTIALS_DIRECTORY"), ControllerVersion: buildIdentity,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := controller.Close(); err != nil {
			t.Errorf("close controller: %v", err)
		}
	})
	handler, err := managementHandler(controller, value.Controller.ManagementAPI)
	if err != nil {
		t.Fatal(err)
	}
	return controller, handler
}

func postReplayDefinition(t *testing.T, client *http.Client, base, secret, body string) (*http.Response, error) {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, base+"/v1/servers", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+secret)
	request.Header.Set("Idempotency-Key", lostDefineKey)
	return client.Do(request)
}

func assertChangedDefineReplayConflicts(t *testing.T, client *http.Client, base, secret string) {
	t.Helper()
	changed := strings.Replace(restartDefinition, `"Server 1"`, `"Changed name"`, 1)
	response, err := postReplayDefinition(t, client, base, secret, changed)
	if err != nil {
		t.Fatal(err)
	}
	defer closeReplayBody(t, response)
	var problem struct {
		ProtocolError struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"protocol_error"`
	}
	if err := json.NewDecoder(response.Body).Decode(&problem); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusConflict || response.Header.Get("Location") != "" ||
		problem.ProtocolError.Code != "core.operation.idempotency_conflict" ||
		problem.ProtocolError.Message != "The Idempotency-Key was already used with a different request." {
		t.Fatalf("changed replay = HTTP %d, problem %+v, want the idempotency conflict without a Location", response.StatusCode, problem.ProtocolError)
	}
}

func closeReplayBody(t *testing.T, response *http.Response) {
	t.Helper()
	if err := response.Body.Close(); err != nil {
		t.Errorf("close replay response: %v", err)
	}
}
