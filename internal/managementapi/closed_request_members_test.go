package managementapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/acceptance"
	"github.com/amibamae/gameserver-controller/internal/authkey"
	"github.com/amibamae/gameserver-controller/internal/store"
)

func TestDefineRejectsUnknownNestedMemberBeforeAcceptance(t *testing.T) {
	f := newAPIFixture(t)
	token := f.as("definer", authkey.Scope{Permission: "server.define", Environment: "staging", Resource: "paper-new"})
	plans := 0
	f.controller.planner = acceptance.OperationPlanFunc(func(ctx context.Context, record store.OperationRecord) ([]store.OperationStep, error) {
		plans++
		return testOperationPlan(ctx, record)
	})

	const key = "same-key-after-validation"
	const prefix = `{"operation_type":"server.define","parameters":`
	valid := definitionFor("paper-new", "staging", "Paper")
	const gameMember = `"game":{"adapter_id"`
	invalid := strings.Replace(valid, gameMember, `"game":{"future_flag":true,"adapter_id"`, 1)
	if invalid == valid {
		t.Fatal("could not add an unknown member to the nested game object")
	}

	refused := f.do(http.MethodPost, "/v1/servers", token, key, prefix+invalid+"}")
	assertUnknownNestedMemberRefusal(t, refused, plans)
	locks, err := f.controller.store.ListResourceLocks()
	if err != nil || len(locks) != 0 {
		t.Fatalf("rejected request left locks %v, err %v", locks, err)
	}

	accepted := f.do(http.MethodPost, "/v1/servers", token, key, prefix+valid+"}")
	if accepted.Code != http.StatusAccepted || accepted.Header().Get("Location") == "" || plans != 1 {
		t.Fatalf("corrected request using the same key = HTTP %d %s, Location %q, plans %d", accepted.Code, accepted.Body, accepted.Header().Get("Location"), plans)
	}
}

func assertUnknownNestedMemberRefusal(t *testing.T, refused *httptest.ResponseRecorder, plans int) {
	t.Helper()
	if refused.Code != http.StatusBadRequest || protocolCode(t, refused) != "core.validation.invalid_request" {
		t.Fatalf("unknown nested member = HTTP %d %s, want 400 core.validation.invalid_request", refused.Code, refused.Body)
	}
	if plans != 0 || refused.Header().Get("Location") != "" {
		t.Fatalf("rejected request made %d plans and returned Location %q", plans, refused.Header().Get("Location"))
	}
}
