package controllerruntime_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/authkey"
	runtime "github.com/amibamae/gameserver-controller/internal/controllerruntime"
	"github.com/amibamae/gameserver-controller/internal/managementapi"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const referenceHTTPAudience = "reference-management-test"

func TestPerServerManagementSubmitRunsReferenceLifecycle(t *testing.T) {
	fixture := runtime.NewManagementReferenceFixture(t)
	h := startReferenceHTTP(t, fixture, false)
	h.runLifecycle(t)
	fixture.AssertLifecycleCalls(t)
}

func TestPerServerManagementSubmitRefusesExpiredOperationAfterRestart(t *testing.T) {
	fixture := runtime.NewManagementReferenceFixture(t)
	before := startReferenceHTTP(t, fixture, false)
	expired := before.runLifecycle(t)
	secret := before.secret
	before.close(t)
	fixture.RemoveCompletedOperation(t, expired)

	after := openReferenceHTTP(t, fixture, false)
	after.secret = secret
	for range 2 {
		response := after.submit(t, "server.start")
		assertReferenceProblem(t, response, http.StatusConflict, "core.operation.idempotency_key_expired")
	}
	if _, err := after.controller.Store.GetOperation(expired); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expired operation was recreated: %v", err)
	}
	assertNoReferenceAcceptance(t, after.controller)
	fixture.AssertLifecycleCalls(t)
}

func TestPerServerManagementSubmitRefusesMissingNetworkBeforeAcceptance(t *testing.T) {
	fixture := runtime.NewManagementReferenceFixture(t)
	h := startReferenceHTTP(t, fixture, true)
	h.run(t, "server.define", protocolstate.ServerUnprovisioned)
	if !h.controller.SupportsServerOperation("server.provision", runtime.ManagementReferenceServer, runtime.ManagementReferenceEnvironment) {
		t.Fatal("reference provision must be supported before checking network capabilities")
	}
	response := h.submit(t, "server.provision")
	assertReferenceProblem(t, response, http.StatusUnprocessableEntity, "core.network.capability_missing")
	assertNoReferenceAcceptance(t, h.controller)
	fixture.AssertNoProviderCalls(t)
}

type referenceHTTP struct {
	controller *runtime.Runtime
	handler    http.Handler
	ctx        context.Context
	secret     string
}

func startReferenceHTTP(t *testing.T, fixture runtime.ManagementReferenceFixture, missingDNS bool) *referenceHTTP {
	t.Helper()
	h := openReferenceHTTP(t, fixture, missingDNS)
	manager, err := authkey.NewManager(h.controller.Store)
	if err != nil {
		t.Fatal(err)
	}
	var scopes []authkey.Scope
	for _, operation := range []string{"server.define", "server.provision", "server.stop", "server.start", "server.inspect"} {
		scopes = append(scopes, authkey.Scope{Permission: operation, Environment: runtime.ManagementReferenceEnvironment, Resource: runtime.ManagementReferenceServer})
	}
	now := time.Now().UTC()
	key, err := manager.Issue(authkey.IssueRequest{ActorID: "reference-http", Audience: referenceHTTPAudience,
		Scopes: scopes, CreatedBy: "test", CreatedAt: now, ExpiresAt: now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	h.secret = key.Secret
	return h
}

func openReferenceHTTP(t *testing.T, fixture runtime.ManagementReferenceFixture, missingDNS bool) *referenceHTTP {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	h := &referenceHTTP{controller: fixture.Open(t, missingDNS), ctx: ctx}
	t.Cleanup(cancel)
	t.Cleanup(func() { h.close(t) })
	manager, err := authkey.NewManager(h.controller.Store)
	if err != nil {
		t.Fatal(err)
	}
	h.handler, err = managementapi.NewAPIHandler(managementapi.Config{
		Store: h.controller.Store, Controller: h.controller, Authenticator: manager,
		Audience: referenceHTTPAudience, ProtocolVersion: h.controller.Schemas.ProtocolVersion(),
	})
	if err != nil {
		t.Fatal(err)
	}
	h.controller.StartRunner(ctx, nil)
	return h
}

func (h *referenceHTTP) close(t *testing.T) {
	t.Helper()
	if h.controller == nil {
		return
	}
	if err := h.controller.Close(); err != nil {
		t.Error(err)
	}
	h.controller = nil
}

func (h *referenceHTTP) submit(t *testing.T, operation string) *httptest.ResponseRecorder {
	t.Helper()
	path := "/v1/servers"
	if operation != "server.define" {
		path += "/" + runtime.ManagementReferenceServer + "/operations"
	}
	request := httptest.NewRequestWithContext(h.ctx, http.MethodPost, "https://controller.test"+path, bytes.NewReader(runtime.ManagementReferenceRequest(t, operation)))
	request.Header.Set("Authorization", "Bearer "+h.secret)
	request.Header.Set("Idempotency-Key", "reference-"+operation)
	response := httptest.NewRecorder()
	h.handler.ServeHTTP(response, request)
	return response
}

func (h *referenceHTTP) runLifecycle(t *testing.T) string {
	t.Helper()
	h.run(t, "server.define", protocolstate.ServerUnprovisioned)
	h.run(t, "server.provision", protocolstate.ServerReady)
	h.run(t, "server.stop", protocolstate.ServerStopped)
	return h.run(t, "server.start", protocolstate.ServerReady)
}

func (h *referenceHTTP) run(t *testing.T, operation string, expected protocolstate.ServerState) string {
	t.Helper()
	response := h.submit(t, operation)
	id, ok := strings.CutPrefix(response.Header().Get("Location"), "/v1/operations/")
	if response.Code != http.StatusAccepted || !ok || id == "" {
		t.Fatalf("%s submit = HTTP %d %s, want accepted operation", operation, response.Code, response.Body)
	}
	record := runtime.WaitManagementReferenceOperation(t, h.ctx, h.controller, id)
	server, err := h.controller.Store.GetLogicalServer(runtime.ManagementReferenceEnvironment, runtime.ManagementReferenceServer)
	if err != nil || server.Record.LifecycleState != expected || record.ActorID != "reference-http" {
		t.Fatalf("%s completion recorded state %s by actor %s, error %v, want %s", operation, server.Record.LifecycleState, record.ActorID, err, expected)
	}
	return id
}

func assertReferenceProblem(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var body struct {
		ProtocolError struct {
			Code string `json:"code"`
		} `json:"protocol_error"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || response.Code != status ||
		body.ProtocolError.Code != code || response.Header().Get("Location") != "" {
		t.Fatalf("submit = %d %s, want HTTP %d %s without a Location", response.Code, response.Body, status, code)
	}
}

func assertNoReferenceAcceptance(t *testing.T, controller *runtime.Runtime) {
	t.Helper()
	pending, err := controller.Store.ListRecoverableOperations()
	if err != nil || len(pending) != 0 {
		t.Fatalf("refused submit left %d recoverable operations, error %v", len(pending), err)
	}
	locks, err := controller.Store.ListResourceLocks()
	if err != nil || len(locks) != 0 {
		t.Fatalf("refused submit left %d locks, error %v", len(locks), err)
	}
}
