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
	h := startReferenceHTTP(t, fixture)
	h.runLifecycle(t)
	fixture.AssertLifecycleCalls(t)
}

func TestPerServerManagementSubmitRefusesExpiredOperationAfterRestart(t *testing.T) {
	fixture, expired, secret := prepareExpiredReferenceOperation(t)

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

func TestPerServerManagementSubmitChecksOptOutBeforeExpiredReplay(t *testing.T) {
	fixture, _, secret := prepareExpiredReferenceOperation(t)

	after := openReferenceHTTP(t, fixture, true)
	after.secret = secret
	response := after.submit(t, "server.start")
	assertReferenceProblem(t, response, http.StatusUnprocessableEntity, "core.operation.unsupported_type")
	assertNoReferenceAcceptance(t, after.controller)
	fixture.AssertLifecycleCalls(t)
}

func prepareExpiredReferenceOperation(t *testing.T) (runtime.ManagementReferenceFixture, string, string) {
	t.Helper()
	fixture := runtime.NewManagementReferenceFixture(t)
	before := startReferenceHTTP(t, fixture)
	expired := before.runLifecycle(t)
	secret := before.secret
	before.close(t)
	fixture.RemoveCompletedOperation(t, expired)
	return fixture, expired, secret
}

type referenceHTTP struct {
	controller *runtime.Runtime
	handler    http.Handler
	ctx        context.Context
	secret     string
}

// referenceSubmission is one management request: its operation, its
// Idempotency-Key and its JSON body.
type referenceSubmission struct {
	operation, key string
	body           json.RawMessage
}

func standardReferenceSubmission(t *testing.T, operation string) referenceSubmission {
	t.Helper()
	return referenceSubmission{operation: operation, key: "reference-" + operation, body: runtime.ManagementReferenceRequest(t, operation)}
}

var referenceLifecyclePermissions = []string{"server.define", "server.provision", "server.stop", "server.start", "server.inspect"}

func startReferenceHTTP(t *testing.T, fixture runtime.ManagementReferenceFixture) *referenceHTTP {
	t.Helper()
	h := openReferenceHTTP(t, fixture, false)
	h.issueKey(t, referenceLifecyclePermissions)
	return h
}

// issueKey issues the test actor a key scoped to the reference server for
// each permission.
func (h *referenceHTTP) issueKey(t *testing.T, permissions []string) {
	t.Helper()
	manager, err := authkey.NewManager(h.controller.Store)
	if err != nil {
		t.Fatal(err)
	}
	var scopes []authkey.Scope
	for _, operation := range permissions {
		scopes = append(scopes, authkey.Scope{Permission: operation, Environment: runtime.ManagementReferenceEnvironment, Resource: runtime.ManagementReferenceServer})
	}
	now := time.Now().UTC()
	key, err := manager.Issue(authkey.IssueRequest{ActorID: "reference-http", Audience: referenceHTTPAudience,
		Scopes: scopes, CreatedBy: "test", CreatedAt: now, ExpiresAt: now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	h.secret = key.Secret
}

func openReferenceHTTP(t *testing.T, fixture runtime.ManagementReferenceFixture, optedOut bool) *referenceHTTP {
	t.Helper()
	return serveReferenceHTTP(t, fixture.Open(t, optedOut))
}

// serveReferenceHTTP serves the management API for controller and starts
// its runner. The controller is closed at cleanup unless closed earlier.
func serveReferenceHTTP(t *testing.T, controller *runtime.Runtime) *referenceHTTP {
	t.Helper()
	h := serveReferenceHTTPWithoutRunner(t, controller)
	h.controller.StartRunner(h.ctx, nil)
	return h
}

// serveReferenceHTTPWithoutRunner serves the management API for controller
// without running accepted operations, so they stay pending.
func serveReferenceHTTPWithoutRunner(t *testing.T, controller *runtime.Runtime) *referenceHTTP {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	h := &referenceHTTP{controller: controller, ctx: ctx}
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
	return h.send(t, standardReferenceSubmission(t, operation))
}

func (h *referenceHTTP) send(t *testing.T, submission referenceSubmission) *httptest.ResponseRecorder {
	t.Helper()
	path := "/v1/servers"
	if submission.operation != "server.define" {
		path += "/" + runtime.ManagementReferenceServer + "/operations"
	}
	request := httptest.NewRequestWithContext(h.ctx, http.MethodPost, "https://controller.test"+path, bytes.NewReader(submission.body))
	request.Header.Set("Authorization", "Bearer "+h.secret)
	request.Header.Set("Idempotency-Key", submission.key)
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
	return h.runSubmission(t, standardReferenceSubmission(t, operation), expected)
}

// runSubmission sends submission, waits for its operation and checks the
// server reached expected under the test actor.
func (h *referenceHTTP) runSubmission(t *testing.T, submission referenceSubmission, expected protocolstate.ServerState) string {
	t.Helper()
	operation := submission.operation
	response := h.send(t, submission)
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
