package acceptance

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

type replayPolicy struct {
	allowAuthorizer
	decision error
}

func (p *replayPolicy) AuthorizeReplay(context.Context, string, store.OperationRecord) error {
	return p.decision
}

func TestTerminalReplaySkipsStateDependentPlan(t *testing.T) {
	db, _ := openStore(t)
	policy := &replayPolicy{}
	planCalls := 0
	planner := OperationPlanFunc(func(ctx context.Context, r store.OperationRecord) ([]store.OperationStep, error) {
		planCalls++
		if planCalls > 1 {
			return nil, errors.New("lifecycle has changed")
		}
		return testPlanner().BuildPlan(ctx, r)
	})
	s := customService(t, db, policy, planner)
	ctx := context.Background()
	req := testOperation()
	first, _, err := s.Accept(ctx, "operator", "key", req)
	if err != nil {
		t.Fatal(err)
	}
	terminal := advance(t, db, first, func(r *store.OperationRecord) { r.Status = protocolstate.OperationCancelled })
	got, replayed, err := s.Accept(ctx, "operator", "key", req)
	assertTerminalReplay(t, got, terminal.Record.OperationID, replayed, err)
	changed := req
	changed.RequestSnapshot.Parameters = json.RawMessage(`{"plan":"changed"}`)
	if _, _, err := s.Accept(ctx, "operator", "key", changed); !errors.Is(err, store.ErrIdempotencyConflict) {
		t.Fatalf("changed retry = %v", err)
	}
	policy.decision = ErrUnauthorized
	for _, retry := range []store.OperationRecord{req, changed} {
		if _, _, err := s.Accept(ctx, "operator", "key", retry); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("unauthorized retry = %v", err)
		}
	}
	if planCalls != 1 {
		t.Fatalf("planner called %d times, want 1", planCalls)
	}
	expectStored(t, db, 0, 0, "terminal replay")
}

func TestReplayRejectsFingerprintFromDifferentParameters(t *testing.T) {
	db, _ := openStore(t)
	s := customService(t, db, &replayPolicy{}, testPlanner())
	ctx := context.Background()
	request := testOperation()
	first, _, err := s.Accept(ctx, "operator", "key", request)
	if err != nil {
		t.Fatal(err)
	}

	changed := request
	changed.RequestFingerprint = first.Record.RequestFingerprint
	changed.RequestSnapshot.Parameters = json.RawMessage(`{"plan":"changed"}`)
	got, replayed, err := s.Accept(ctx, "operator", "key", changed)
	const want = "invalid operation request: supplied request fingerprint does not match validated parameters"
	if !errors.Is(err, ErrFingerprintMismatch) || err.Error() != want || replayed || got.Record.OperationID != "" {
		t.Fatalf("mismatched fingerprint returned operation %q, replayed=%v, err=%v", got.Record.OperationID, replayed, err)
	}
	still, err := db.GetOperation(first.Record.OperationID)
	if err != nil || still.Revision != first.Revision {
		t.Fatalf("rejected replay changed the retained operation: revision=%d, err=%v", still.Revision, err)
	}
	expectStored(t, db, 1, 1, "rejected replay with mismatched fingerprint")
}

func TestReplayWhenConcurrentAcceptanceChangesPlanningState(t *testing.T) {
	db, _ := openStore(t)
	winner := newTestService(t, db, defaultKeyring(t))
	var winningID string
	// Install the competing acceptance between the first lookup and the
	// planner's failed state check. This interleaving needs no timer or sleep.
	planner := OperationPlanFunc(func(ctx context.Context, _ store.OperationRecord) ([]store.OperationStep, error) {
		accepted := acceptCompetingReplayRequest(t, ctx, winner)
		winningID = accepted.Record.OperationID
		advance(t, db, accepted, func(r *store.OperationRecord) { r.Status = protocolstate.OperationCancelled })
		return nil, errors.New("lifecycle changed during planning")
	})
	s := customService(t, db, &replayPolicy{}, planner)
	got, replayed, err := s.Accept(context.Background(), "operator", "key", testOperation())
	assertTerminalReplay(t, got, winningID, replayed, err)
	expectStored(t, db, 0, 0, "concurrent winner already finished")
}

func TestCancelledPlanningFallbackPreservesConcurrentAcceptance(t *testing.T) {
	db, _ := openStore(t)
	winner := newTestService(t, db, defaultKeyring(t))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var winningID string
	planner := OperationPlanFunc(func(ctx context.Context, _ store.OperationRecord) ([]store.OperationStep, error) {
		winningID = acceptCompetingReplayRequest(t, ctx, winner).Record.OperationID
		cancel()
		return nil, errors.New("lifecycle changed during planning")
	})
	s := customService(t, db, &replayPolicy{}, planner)
	got, replayed, err := s.Accept(ctx, "operator", "key", testOperation())
	if err != context.Canceled || replayed || got.Record.OperationID != "" {
		t.Fatalf("cancelled submission returned operation %q, replayed=%v, err=%v", got.Record.OperationID, replayed, err)
	}
	expectStored(t, db, 1, 1, "concurrent acceptance after request cancellation")

	got, replayed, err = s.Accept(context.Background(), "operator", "key", testOperation())
	if err != nil || !replayed || got.Record.OperationID != winningID || got.Record.Status != protocolstate.OperationPending {
		t.Fatalf("fresh retry returned %q/%q, replayed=%v, err=%v; want pending operation %q",
			got.Record.OperationID, got.Record.Status, replayed, err, winningID)
	}
	expectStored(t, db, 1, 1, "fresh retry replays the concurrent acceptance")
}

func acceptCompetingReplayRequest(t *testing.T, ctx context.Context, s *Service) store.StoredOperation {
	t.Helper()
	accepted, replayed, err := s.Accept(ctx, "operator", "key", testOperation())
	if err != nil || replayed {
		t.Fatalf("competing acceptance replayed=%v, err=%v", replayed, err)
	}
	return accepted
}

func assertTerminalReplay(t *testing.T, got store.StoredOperation, wantID string, replayed bool, err error) {
	t.Helper()
	if err != nil || !replayed || got.Record.OperationID != wantID || got.Record.Status != protocolstate.OperationCancelled {
		t.Fatalf("terminal replay = %s/%s, replayed=%v, err=%v; want cancelled operation %s",
			got.Record.OperationID, got.Record.Status, replayed, err, wantID)
	}
}
