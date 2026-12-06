package managementapi

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/authkey"
	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/workflow"
)

func TestStartInWrongLifecycleStateReturnsConflict(t *testing.T) {
	f := newAPIFixture(t)
	f.define(t, "paper-test", "staging")
	registry, err := adapter.NewRegistry(f.controller.schemas)
	if err != nil {
		t.Fatal(err)
	}
	start, err := workflow.NewServerStartWorkflow(f.controller.store, registry, f.controller.schemas, unusedStartProfile{t}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	f.controller.planner = start
	f.controller.registered = []string{"server.start"}
	f.controller.network = map[string]bool{"paper-test": true}

	token := f.as("starter",
		authkey.Scope{Permission: "server.inspect", Environment: "staging", Resource: "paper-test"},
		authkey.Scope{Permission: "server.start", Environment: "staging", Resource: "paper-test"})
	response := f.do(http.MethodPost, "/v1/servers/paper-test/operations", token, "start-before-provision", `{"operation_type":"server.start","parameters":{}}`)
	if response.Code != http.StatusConflict || protocolCode(t, response) != "core.operation.conflict" {
		t.Fatalf("start before provision = %d %s, want lifecycle conflict", response.Code, response.Body)
	}
	pending, err := f.controller.store.ListRecoverableOperations()
	if err != nil || len(pending) != 0 || response.Header().Get("Location") != "" {
		t.Fatalf("start was recorded after refusal: %d recoverable operations, Location %q, error %v", len(pending), response.Header().Get("Location"), err)
	}
}

type unusedStartProfile struct{ t *testing.T }

func (p unusedStartProfile) ResolveServerStart(context.Context, store.LogicalServer) (workflow.ServerStartProfile, error) {
	p.t.Helper()
	p.t.Fatal("a lifecycle conflict must be rejected before resolving a start profile")
	return workflow.ServerStartProfile{}, nil
}
