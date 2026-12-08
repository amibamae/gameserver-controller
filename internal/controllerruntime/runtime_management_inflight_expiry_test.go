package controllerruntime_test

import (
	"context"
	"encoding/json"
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

func TestAcceptedStartCompletesWhenSubmittingKeyExpiresInFlight(t *testing.T) {
	fixture := runtime.NewManagementReferenceFixture(t)
	setup := startReferenceHTTP(t, fixture)
	setup.run(t, "server.define", protocolstate.ServerUnprovisioned)
	setup.run(t, "server.provision", protocolstate.ServerReady)
	setup.run(t, "server.stop", protocolstate.ServerStopped)
	setup.close(t)

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	r := fixture.OpenWithHeldStartReply(t)
	manager, err := authkey.NewManager(r.Store)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	authTime := now.Add(-time.Hour)
	submitter, reader := issueInFlightExpiryKeys(t, manager, authTime, now)
	handler, err := managementapi.NewAPIHandler(managementapi.Config{
		Store: r.Store, Controller: r, Authenticator: manager, Audience: referenceHTTPAudience,
		ProtocolVersion: r.Schemas.ProtocolVersion(), Clock: func() time.Time { return authTime },
	})
	if err != nil {
		t.Fatal(err)
	}
	h := &referenceHTTP{controller: r, handler: handler, ctx: ctx, secret: submitter.Secret}
	r.StartRunner(ctx, nil)
	location, id := acceptStartBeforeExpiry(t, h)
	fixture.WaitForHeldStartReply(t, ctx)
	assertStartStillInFlight(t, r, id)

	// Cross the original key's real expiry only after the adapter started
	// the unit. The durable operation is still running with no start reply.
	authTime = now
	assertExpiredInFlightKeyRefused(t, h, location)
	fixture.ReleaseHeldStartReply(t)
	runtime.WaitManagementReferenceOperation(t, ctx, r, id)
	assertReaderSeesOriginalStart(t, getInFlightExpiryOperation(h, location, reader.Secret), id, submitter.ActorID)
	fixture.AssertLifecycleCalls(t)
}

func issueInFlightExpiryKeys(t *testing.T, manager *authkey.Manager, accepted, now time.Time) (authkey.IssuedKey, authkey.IssuedKey) {
	t.Helper()
	inspect := authkey.Scope{Permission: "server.inspect", Environment: runtime.ManagementReferenceEnvironment, Resource: runtime.ManagementReferenceServer}
	start := inspect
	start.Permission = "server.start"
	submitter, err := manager.Issue(authkey.IssueRequest{
		ActorID: "start-submitter", Audience: referenceHTTPAudience, CreatedBy: "test",
		Scopes: []authkey.Scope{start, inspect}, CreatedAt: accepted.Add(-time.Minute), ExpiresAt: accepted.Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	reader, err := manager.Issue(authkey.IssueRequest{
		ActorID: "start-reader", Audience: referenceHTTPAudience, CreatedBy: "test",
		Scopes: []authkey.Scope{inspect}, CreatedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	return submitter, reader
}

func acceptStartBeforeExpiry(t *testing.T, h *referenceHTTP) (string, string) {
	t.Helper()
	accepted := h.submit(t, "server.start")
	location := accepted.Header().Get("Location")
	id, ok := strings.CutPrefix(location, "/v1/operations/")
	if accepted.Code != http.StatusAccepted || !ok || id == "" {
		t.Fatalf("start submission = HTTP %d %s, Location %q", accepted.Code, accepted.Body, location)
	}
	return location, id
}

func assertStartStillInFlight(t *testing.T, r *runtime.Runtime, id string) {
	t.Helper()
	stored, err := r.Store.GetOperation(id)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Record.Status != protocolstate.OperationRunning {
		t.Fatalf("operation status = %s, want running", stored.Record.Status)
	}
	for _, step := range stored.Record.Steps {
		if step.StepID != "start-runtime" {
			continue
		}
		if step.Status != protocolstate.StepRunning || step.Attempt != 1 || len(step.Output) != 0 {
			t.Fatalf("start step = %s, attempt %d, output %s, want running without a reply", step.Status, step.Attempt, step.Output)
		}
		return
	}
	t.Fatal("operation has no start-runtime step")
}

func assertExpiredInFlightKeyRefused(t *testing.T, h *referenceHTTP, location string) {
	t.Helper()
	const unauthorized = "{\"type\":\"about:blank\",\"title\":\"Unauthorized\",\"status\":401}\n"
	for _, response := range []*httptest.ResponseRecorder{
		getInFlightExpiryOperation(h, location, h.secret), h.submit(t, "server.start"),
	} {
		if response.Code != http.StatusUnauthorized || response.Body.String() != unauthorized || response.Header().Get("Location") != "" {
			t.Fatalf("expired submitter returned HTTP %d, want a generic 401 without a receipt", response.Code)
		}
	}
}

func getInFlightExpiryOperation(h *referenceHTTP, location, secret string) *httptest.ResponseRecorder {
	request := httptest.NewRequestWithContext(h.ctx, http.MethodGet, "https://controller.test"+location, nil)
	request.Header.Set("Authorization", "Bearer "+secret)
	response := httptest.NewRecorder()
	h.handler.ServeHTTP(response, request)
	return response
}

func assertReaderSeesOriginalStart(t *testing.T, read *httptest.ResponseRecorder, id, actor string) {
	t.Helper()
	if read.Code != http.StatusOK {
		t.Fatalf("current reader got HTTP %d for the original operation", read.Code)
	}
	var operation store.OperationRecord
	if err := json.Unmarshal(read.Body.Bytes(), &operation); err != nil {
		t.Fatal(err)
	}
	if operation.OperationID != id || operation.ActorID != actor || operation.Status != protocolstate.OperationSucceeded {
		t.Fatalf("read operation = %q by %q in %s, want %q by %q in succeeded", operation.OperationID, operation.ActorID, operation.Status, id, actor)
	}
}
