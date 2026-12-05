package acceptance

import (
	"context"
	"errors"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

func TestDefineRejectsAdapterStepFromTrustedPlanner(t *testing.T) {
	db, _ := openStore(t)
	planner := OperationPlanFunc(func(context.Context, store.OperationRecord) ([]store.OperationStep, error) {
		return []store.OperationStep{{StepID: "planned-create", StepType: "hosting.instance.create", Status: protocolstate.StepPending}}, nil
	})
	s := customService(t, db, allowAuthorizer{}, planner)
	got, replayed, err := s.Accept(context.Background(), "operator", "define-key", defineOperation("server-new"))
	const want = "controller produced an invalid operation plan: server.define must not dispatch adapter steps"
	if !errors.Is(err, ErrInvalidPlan) || err.Error() != want || replayed || got.Record.OperationID != "" {
		t.Fatalf("definition with adapter step returned operation %q, replayed=%v, err=%v", got.Record.OperationID, replayed, err)
	}
	if _, err := db.GetLogicalServer("staging", "server-new"); !errors.Is(err, store.ErrLogicalServerNotFound) {
		t.Fatalf("rejected definition must leave the server absent, got %v", err)
	}
	expectStored(t, db, 0, 0, "rejected trusted plan for definition")
}

func TestPlanAuthorizationDenialLeavesRequestKeyAvailable(t *testing.T) {
	db, _ := openStore(t)
	approvalErr := errors.New("resolved plan requires approval")
	decision := approvalErr
	authorizer := authorizerFunc(func(context.Context, string, store.OperationRecord) error { return decision })
	s := customService(t, db, authorizer, testPlanner())
	ctx := context.Background()
	request := testOperation()
	got, replayed, err := s.Accept(ctx, "operator", "key", request)
	const want = "authorize operation: resolved plan requires approval"
	if !errors.Is(err, approvalErr) || err.Error() != want || replayed || got.Record.OperationID != "" {
		t.Fatalf("plan authorization returned operation %q, replayed=%v, err=%v", got.Record.OperationID, replayed, err)
	}
	expectStored(t, db, 0, 0, "denied trusted plan")

	decision = nil
	got, replayed, err = s.Accept(ctx, "operator", "key", request)
	if err != nil || replayed || got.Record.OperationID == "" {
		t.Fatalf("approved retry returned operation %q, replayed=%v, err=%v", got.Record.OperationID, replayed, err)
	}
	expectStored(t, db, 1, 1, "now approved trusted plan")
}
