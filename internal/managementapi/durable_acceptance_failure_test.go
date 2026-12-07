package managementapi

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/acceptance"
	"github.com/amibamae/gameserver-controller/internal/authkey"
	"github.com/amibamae/gameserver-controller/internal/store"
)

func TestDefineDoesNotReturnReceiptWhenDurableAcceptanceFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "controller.db")
	f := newAPIFixtureAt(t, path)
	token := f.as("operator", authkey.Scope{Permission: "server.define", Environment: "staging", Resource: "paper-new"})
	reachedPlan := false
	f.controller.planner = acceptance.OperationPlanFunc(func(_ context.Context, _ store.OperationRecord) ([]store.OperationStep, error) {
		reachedPlan = true
		// A closed store after planning forces an actual durable write refusal.
		if err := f.controller.store.Close(); err != nil {
			t.Fatal(err)
		}
		return nil, nil
	})

	body := `{"operation_type":"server.define","parameters":` + definitionFor("paper-new", "staging", "Paper") + "}"
	response := f.do(http.MethodPost, "/v1/servers", token, "failed-acceptance", body)
	const problem = "{\"type\":\"about:blank\",\"title\":\"Internal Server Error\",\"status\":500}\n"
	if !reachedPlan || response.Code != http.StatusInternalServerError || response.Body.String() != problem ||
		response.Header().Get("Location") != "" {
		t.Fatalf("failed acceptance returned %d %s; want generic 500 with no operation receipt", response.Code, response.Body)
	}

	reopened := newAPIFixtureAt(t, path)
	pending, err := reopened.controller.store.ListRecoverableOperations()
	if err != nil || len(pending) != 0 {
		t.Fatalf("failed acceptance left %d recoverable operations, error %v", len(pending), err)
	}
	locks, err := reopened.controller.store.ListResourceLocks()
	if err != nil || len(locks) != 0 {
		t.Fatalf("failed acceptance left %d locks, error %v", len(locks), err)
	}
	retry := reopened.do(http.MethodPost, "/v1/servers", reopened.as("operator",
		authkey.Scope{Permission: "server.define", Environment: "staging", Resource: "paper-new"}), "failed-acceptance", body)
	if retry.Code != http.StatusAccepted || retry.Header().Get("Location") == "" {
		t.Fatalf("retry after reopening returned %d %s; want a fresh accepted operation", retry.Code, retry.Body)
	}
}
