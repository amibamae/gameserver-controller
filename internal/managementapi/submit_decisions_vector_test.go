package managementapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

type submitDecisionRequest struct {
	path, key, body, changedBody string
}

func (request submitDecisionRequest) acceptPrior(t *testing.T, f *apiFixture, token, priorUse string) string {
	t.Helper()
	priorBody := request.body
	if priorUse == "different_request" {
		priorBody = request.changedBody
	}
	priorKey := request.key
	if priorUse == "other_key" {
		priorKey += "-prior"
	}
	response := f.do(http.MethodPost, request.path, token, priorKey, priorBody)
	if response.Code != http.StatusAccepted {
		t.Fatalf("prior request = %d %s", response.Code, response.Body)
	}
	return submitDecisionOperationID(t, response)
}

// submitDecisionCaseBody returns body with the case's replay_deadline, if
// any, added as the request deadline.
func submitDecisionCaseBody(body string, c map[string]any) string {
	deadline, ok := c["replay_deadline"].(string)
	if !ok {
		return body
	}
	return strings.TrimSuffix(body, "}") + `,"deadline":"` + deadline + `"}`
}

func expirePriorSubmitDecision(t *testing.T, f *apiFixture, path, operationID, operationType string) {
	t.Helper()
	finishPriorSubmitDecision(t, f, operationID, operationType)
	if err := f.controller.store.Close(); err != nil {
		t.Fatal(err)
	}
	expireTestOperation(t, path, operationID)
}

func finishPriorSubmitDecision(t *testing.T, f *apiFixture, operationID, operationType string) {
	t.Helper()
	if operationType == "server.define" {
		finished, err := f.engine.Run(context.Background(), operationID)
		if err != nil || finished.Record.Status != protocolstate.OperationSucceeded {
			t.Fatalf("prior define finished as %q, %v", finished.Record.Status, err)
		}
		return
	}
	// The test submit workflow has no runner. Model a terminal operation
	// that finished before any adapter call.
	operation, err := f.controller.store.GetOperation(operationID)
	if err != nil {
		t.Fatal(err)
	}
	operation.Record.Status = protocolstate.OperationCancelled
	if _, err := f.controller.store.UpdateOperation(operation.Revision, operation.Record); err != nil {
		t.Fatalf("mark prior submission terminal: %v", err)
	}
}

func assertSubmitDecisionOutcome(t *testing.T, f *apiFixture, response *httptest.ResponseRecorder, want map[string]any, priorID string) {
	t.Helper()
	accepted := response.Code == http.StatusAccepted
	if float64(response.Code) != want["status"].(float64) || accepted != want["accepted"].(bool) {
		t.Fatalf("status = %d, want %v: %s", response.Code, want["status"], response.Body)
	}
	if accepted {
		if replayed := submitDecisionOperationID(t, response) == priorID; replayed != want["replayed"].(bool) {
			t.Fatalf("replayed = %v, want %v", replayed, want["replayed"])
		}
		return
	}
	if got := protocolCode(t, response); got != want["error_code"] {
		t.Fatalf("error code = %v, want %v", got, want["error_code"])
	}
	if location := response.Header().Get("Location"); location != "" {
		t.Fatalf("refused request returned Location %q", location)
	}
	if want["error_code"] == "core.operation.idempotency_key_expired" {
		assertNoRecoverableSubmitDecision(t, f)
	}
}

func submitDecisionOperationID(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	var operation store.OperationRecord
	if err := json.Unmarshal(response.Body.Bytes(), &operation); err != nil || operation.OperationID == "" {
		t.Fatalf("accepted body = %s", response.Body)
	}
	if got := response.Header().Get("Location"); got != "/v1/operations/"+operation.OperationID {
		t.Fatalf("Location = %q", got)
	}
	return operation.OperationID
}

func assertNoRecoverableSubmitDecision(t *testing.T, f *apiFixture) {
	t.Helper()
	pending, err := f.controller.store.ListRecoverableOperations()
	if err != nil || len(pending) != 0 {
		t.Fatalf("recoverable operations after expired-key rejection = %d, %v", len(pending), err)
	}
}
