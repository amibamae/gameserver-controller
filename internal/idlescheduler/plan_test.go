package idlescheduler

import (
	"context"
	"errors"
	"testing"
	"time"
)

func assertPlan(t *testing.T, h *harness, executeAt float64) {
	t.Helper()
	before := h.requester.count()
	got := h.tickOne(t)
	if got.ShutdownRequested || got.Reason != ReasonShutdownPlanned || !got.NotBefore.Equal(at(executeAt)) {
		t.Fatalf("outcome = %+v, want plan only for %v", got, at(executeAt))
	}
	if h.requester.count() != before {
		t.Fatal("the decision window must not request shutdown")
	}
}

func TestPlanFailsClosedIfConditionsChange(t *testing.T) {
	tests := []struct {
		name     string
		edit     func(*Server)
		atMinute float64
		reason   string
	}{
		{"player returns", func(s *Server) { s.Idle.IdleSince = time.Time{} }, 55, "server_has_players"},
		{"idle evidence lost", func(s *Server) { s.Idle.Observed = false }, 55, ReasonMissingIdleEvidence},
		{"new idle period", func(s *Server) { s.Idle.IdleSince = at(20) }, 55, "waiting_for_decision_window"},
		{"new instance", func(s *Server) { s.CreatedAt = at(1) }, 56, "waiting_for_decision_window"},
		{"operator opts out", func(s *Server) { s.IdleShutdown = 0 }, 55, ReasonIdleShutdownDisabled},
		{"end of billing hour", func(_ *Server) {}, 60, "waiting_for_decision_window"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, at(53), idleServer())
			assertPlan(t, h, 55)
			tc.edit(&h.inventory.servers[0])
			h.clock.set(at(tc.atMinute))
			got := h.tickOne(t)
			if got.ShutdownRequested || got.Reason != tc.reason || h.requester.count() != 0 {
				t.Fatalf("outcome = %+v and %d requests, want reason %q and no request", got, h.requester.count(), tc.reason)
			}
		})
	}
}

func TestBillingCutoffIsExclusiveAtSubmission(t *testing.T) {
	for _, tc := range []struct {
		name      string
		now       time.Time
		requested bool
	}{
		{"59:59", at(60).Add(-time.Second), true},
		{"60:00", at(60), false},
		{"60:01", at(60).Add(time.Second), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, at(53), idleServer())
			assertPlan(t, h, 55)
			h.clock.set(tc.now)
			got := h.tickOne(t)
			if got.ShutdownRequested != tc.requested {
				t.Fatalf("outcome = %+v; requested = %t expected", got, tc.requested)
			}
			if !tc.requested {
				if h.requester.count() != 0 {
					t.Fatal("expired plan reached the requester")
				}
				return
			}
			if h.requester.count() != 1 || !h.requester.requests[0].BillingCutoff.Equal(at(60)) {
				t.Fatalf("requests = %+v; want one with cutoff %v", h.requester.requests, at(60))
			}
		})
	}
}

func TestInventoryFailureDropsThePlan(t *testing.T) {
	h := newHarness(t, at(53), idleServer())
	assertPlan(t, h, 55)
	h.clock.set(at(54))
	h.inventory.err = errors.New("inventory unavailable")
	if h.scheduler.Tick(context.Background()).Err == nil {
		t.Fatal("want inventory error")
	}
	h.inventory.err = nil
	h.clock.set(at(55))
	if got := h.tickOne(t); got.ShutdownRequested || h.requester.count() != 0 {
		t.Fatalf("outcome = %+v, want no action without a valid plan", got)
	}
}

func TestDecisionWindowCannotConsumeEntireBillingIncrement(t *testing.T) {
	server := idleServer()
	server.Scaling.DecisionWindowEnd = "60m"
	h := newHarness(t, at(53), server)
	if got := h.tickOne(t); got.Reason != ReasonNoShutdownTime || h.requester.count() != 0 {
		t.Fatalf("outcome = %+v, want no execution time", got)
	}
}
