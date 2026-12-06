package managementapi

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/authkey"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

const (
	retainedServer     = "retained-submit"
	retainedSubmitPath = "/v1/servers/" + retainedServer + "/operations"
	retainedSubmitBody = `{"operation_type":"server.start","parameters":{}}`
	retainedSubmitKey  = "start-once"
)

func TestSubmitRetryAfterOperationExpiry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "controller.db")
	inspect := authkey.Scope{Permission: "server.inspect", Environment: "staging", Resource: retainedServer}
	start := authkey.Scope{Permission: "server.start", Environment: "staging", Resource: retainedServer}
	id := seedRetainedSubmit(t, path, inspect, start)
	expireTestOperation(t, path, id)
	f := newAPIFixtureAt(t, path)
	authorized := f.as("operator/authorized", inspect, start)
	inaccessible := f.as("operator/no-inspect", start)
	denied := f.as("operator/no-start", inspect)
	for _, tc := range []struct {
		name, token string
		workflows   []string
		network     bool
		status      int
		code        any
	}{
		{"inaccessible target", inaccessible, nil, false, http.StatusNotFound, nil},
		{"missing permission", denied, nil, false, http.StatusForbidden, "core.authorization.denied"},
		{"unsupported workflow", authorized, nil, false, http.StatusUnprocessableEntity, "core.operation.unsupported_type"},
		{"unsatisfied network", authorized, []string{"server.start"}, false, http.StatusUnprocessableEntity, "core.network.capability_missing"},
		{"matching tombstone", authorized, []string{"server.start"}, true, http.StatusConflict, "core.operation.idempotency_key_expired"},
		{"repeated matching tombstone", authorized, []string{"server.start"}, true, http.StatusConflict, "core.operation.idempotency_key_expired"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.controller.registered = tc.workflows
			f.controller.network = map[string]bool{retainedServer: tc.network}
			response := f.do(http.MethodPost, retainedSubmitPath, tc.token, retainedSubmitKey, retainedSubmitBody)
			if response.Code != tc.status || protocolCode(t, response) != tc.code {
				t.Fatalf("retry = %d %s, want %d (%v)", response.Code, response.Body, tc.status, tc.code)
			}
			if location := response.Header().Get("Location"); location != "" {
				t.Fatalf("rejected retry returned Location %q", location)
			}
		})
	}
	// The fixture has no background runner. Any new acceptance would still be pending.
	pending, err := f.controller.store.ListRecoverableOperations()
	if err != nil || len(pending) != 0 {
		t.Fatalf("recoverable operations after retries = %d, %v", len(pending), err)
	}
}

func seedRetainedSubmit(t *testing.T, path string, inspect, start authkey.Scope) string {
	t.Helper()
	f := newAPIFixtureAt(t, path)
	f.define(t, retainedServer, "staging")
	f.controller.registered = []string{"server.start"}
	f.controller.network = map[string]bool{retainedServer: true}
	token := f.as("operator", inspect, start)
	response := f.do(http.MethodPost, retainedSubmitPath, token, retainedSubmitKey, retainedSubmitBody)
	if response.Code != http.StatusAccepted {
		t.Fatalf("initial submit = %d %s", response.Code, response.Body)
	}
	id := strings.TrimPrefix(response.Header().Get("Location"), "/v1/operations/")
	accepted, err := f.controller.store.GetOperation(id)
	if err != nil {
		t.Fatal(err)
	}
	// Cancel the undispatched operation to release its lock before retention.
	accepted.Record.Status = protocolstate.OperationCancelled
	if _, err = f.controller.store.UpdateOperation(accepted.Revision, accepted.Record); err != nil {
		t.Fatal(err)
	}
	if err := f.controller.store.Close(); err != nil {
		t.Fatal(err)
	}
	return id
}
