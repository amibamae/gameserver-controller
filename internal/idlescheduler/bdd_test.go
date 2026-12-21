// Copyright 2026 amibamae. Licensed under BSD-3-Clause.
package idlescheduler

import (
	"context"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/scalingpolicy"
)

var created = time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC)

func at(minutes float64) time.Time {
	return created.Add(time.Duration(minutes * float64(time.Minute)))
}

func mustResolve(t *testing.T, settings scalingpolicy.Settings) scalingpolicy.Policy {
	t.Helper()
	policy, err := scalingpolicy.Resolve(settings)
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

// serverForWindow returns a Server configured for shutdown testing in either the first or second billing increment.
// First billing hour (10:00-11:00): window is 10:58-10:59
// Second billing hour (11:00-12:00): window is 11:58-11:59
//
// To allow shutdown at now=windowStart, we need: idleUntil <= now
// idleUntil = idleSince + IdleShutdown (30 min)
// So for now=10:58, we need idleUntil <= 10:58, meaning idleSince <= 27:54.
func serverForWindow(firstWindow bool) Server {
	settings := scalingpolicy.Settings{
		BillingIncrement:             "60m",
		HourlyCost:                   "0.036",
		IgnoreBillingBelowHourlyCost: "0.01",
	}

	var incrementStart time.Time
	if firstWindow {
		// First window at 10:58 (58 minutes from 10:00)
		incrementStart = created // 10:00
	} else {
		// Second window at 11:58 (58 minutes from 11:00)
		incrementStart = created.Add(60 * time.Minute) // 11:00
	}

	return Server{
		ID:           "test-srv",
		CreatedAt:    incrementStart,
		Idle:         IdleEvidence{Observed: true, IdleSince: incrementStart.Add(-30 * time.Minute).Add(-27 * time.Second)}, // idle until 10:27:54 or 11:27:54
		IdleShutdown: 30 * time.Minute,
		Scaling:      settings,
	}
}

// serverNotYetIdle returns a Server that just became idle but isn't ready for shutdown yet.
func serverNotYetIdle() Server {
	settings := scalingpolicy.Settings{
		BillingIncrement:             "60m",
		HourlyCost:                   "0.036",
		IgnoreBillingBelowHourlyCost: "0.01",
	}
	return Server{
		ID:           "test-srv-idling",
		CreatedAt:    created,                                         // 10:00
		Idle:         IdleEvidence{Observed: true, IdleSince: at(59)}, // idle until at(89)
		IdleShutdown: 30 * time.Minute,
		Scaling:      settings,
	}
}

// TestRequesterCallCountsAtWindowBoundaries verifies the requester call counts at specific time points:
// - Before window starts: zero calls
// - At exact window start (58:00): one call made (half-open interval includes start)
// - Just past window start (58:01): one request made
// - Mid-window (58-59m): one request made
// - At exact window end (59:00): zero calls (exclusive endpoint)
// - After window ends: no requests until next increment
func TestRequesterCallCountsAtWindowBoundaries(t *testing.T) {
	tests := []struct {
		name        string
		server      Server
		now         time.Time
		expected    int
		description string
	}{
		// First group: first billing hour (window 10:58-10:59), testing boundaries
		{"just before window start", serverForWindow(true), at(57.9), 0, "Before window starts (58m) - no requests"},
		{"at exact window start", serverForWindow(true), at(58.0), 1, "At exact window start - one call made (half-open interval)"},
		{"just past window start", serverForWindow(true), at(58.01), 1, "Just after window starts - request made"},
		{"mid-window", serverForWindow(true), at(58.9), 1, "Inside decision window - request made"},
		{"at exact window end", serverForWindow(true), at(59.0), 0, "At exact window end - zero calls (exclusive endpoint)"},
		{"just after window end", serverForWindow(true), at(59.1), 0, "After window ends - next increment in progress"},
		{"mid next increment", serverForWindow(true), at(65.0), 0, "Middle of billing hour (outside window)"},

		// Second group: testing second billing hour (window 11:58-11:59)
		// Server has been idle since 11:00, so it's ready for shutdown once we hit 11:58
		{"at next window start", serverForWindow(false), at(118.0), 1, "At exact start of second increment window - one call"},
		{"just before second window", serverForWindow(false), at(117.9), 0, "Before second window (11:58) - no calls yet"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requester := &fakeRequester{}
			scheduler, err := New(&fakeClock{now: tt.now}, &fakeInventory{servers: []Server{tt.server}}, requester)
			if err != nil {
				t.Fatal(err)
			}

			report := scheduler.Tick(context.Background())
			if report.Err != nil {
				t.Fatalf("tick error: %v", report.Err)
			}

			// Count how many shutdown requests were made for this server
			var count int
			for _, req := range requester.requests {
				if req.ServerID == tt.server.ID {
					count++
				}
			}

			if count != tt.expected {
				t.Errorf("now=%v: got %d requests, want %d. Description: %s",
					tt.now, count, tt.expected, tt.description)
				t.Logf("outcome: %+v", report.Outcomes[0])
				t.Logf("requester.requests: %+v", requester.requests)
			} else {
				t.Logf("now=%v: got %d requests (expected), Description: %s",
					tt.now, count, tt.description)
			}
		})
	}
}

// TestRequesterCallCountsWithIdleThreshold verifies that the requester is not called
// until the server has been idle long enough (idleShutdown threshold), and within a decision window.
func TestRequesterCallCountsWithIdleThreshold(t *testing.T) {
	tests := []struct {
		name        string
		server      Server
		now         time.Time
		expected    int
		description string
	}{
		// First billing hour (10:00-11:00), window is 10:58-10:59
		{"idle too short before window", func() Server {
			return Server{ID: "test-srv-a", CreatedAt: created, Idle: IdleEvidence{Observed: true, IdleSince: at(27.9)}, IdleShutdown: 30 * time.Minute, Scaling: scalingpolicy.Settings{BillingIncrement: "60m", HourlyCost: "0.036", IgnoreBillingBelowHourlyCost: "0.01"}}
		}(), at(57.9), 0, "Before window (10:58) - no request"},

		// Inside window [58,59), server idle until created + 27.9m < now=10:58, should shutdown
		{"idle meets threshold in first window", func() Server {
			return Server{ID: "test-srv-b", CreatedAt: created, Idle: IdleEvidence{Observed: true, IdleSince: at(27.9)}, IdleShutdown: 30 * time.Minute, Scaling: scalingpolicy.Settings{BillingIncrement: "60m", HourlyCost: "0.036", IgnoreBillingBelowHourlyCost: "0.01"}}
		}(), at(58.1), 1, "In window, idle long enough - request made"},

		// Second billing hour (11:00-12:00)
		// createdAt = 11:00, so offsets are from 11:00
		{"before second window", func() Server {
			return Server{ID: "test-srv-c", CreatedAt: created.Add(60 * time.Minute), Idle: IdleEvidence{Observed: true, IdleSince: created.Add(time.Duration((-32. + 58 + 117.9) / 60 * float64(time.Minute)))}, IdleShutdown: 30 * time.Minute, Scaling: scalingpolicy.Settings{BillingIncrement: "60m", HourlyCost: "0.036", IgnoreBillingBelowHourlyCost: "0.01"}}
		}(), at(117.9), 0, "Before second window (11:58) - no request"},
		{"in second window", func() Server {
			return Server{ID: "test-srv-d", CreatedAt: created.Add(60 * time.Minute), Idle: IdleEvidence{Observed: true, IdleSince: created.Add(time.Duration((-32. + 58 + 117.9) / 60 * float64(time.Minute)))}, IdleShutdown: 30 * time.Minute, Scaling: scalingpolicy.Settings{BillingIncrement: "60m", HourlyCost: "0.036", IgnoreBillingBelowHourlyCost: "0.01"}}
		}(), at(118.1), 1, "In second window, idle long enough - request made"},

		// Test with a server that just became idle but hasn't reached the threshold yet
		{"newly idled, short of threshold", func() Server {
			return Server{ID: "test-srv-e", CreatedAt: created, Idle: IdleEvidence{Observed: true, IdleSince: at(5)}, IdleShutdown: 30 * time.Minute, Scaling: scalingpolicy.Settings{BillingIncrement: "60m", HourlyCost: "0.036", IgnoreBillingBelowHourlyCost: "0.01"}}
		}(), at(15), 0, "Only 5 min idle (need 30) - no request"},
		{"newly idled, just reached threshold", func() Server {
			settings := scalingpolicy.Settings{
				BillingIncrement:             "60m",
				HourlyCost:                   "0.036",
				IgnoreBillingBelowHourlyCost: "0.01",
			}

			// For second billing hour (11:00-12:00):
			// Window is at [11:58, 12:07) - first window within that hour
			// At(118.06) = ~11:58:03 (in decision window [11:58, 12:07))
			// To shut down at now=at(118.06), need idleUntil <= now
			// idleUntil = idleSince + 30 min, so idleSince must be <= 11:28:03 (at(88.05))

			return Server{
				ID:        "test-srv",
				CreatedAt: created.Add(60 * time.Minute), // 11:00 (second billing hour start)
				Idle: IdleEvidence{
					Observed:  true,
					IdleSince: at(88.05), // 11:28:03, idle until 11:58:03
				},
				IdleShutdown: 30 * time.Minute,
				Scaling:      settings,
			}
		}(), at(118.06), 1, "At ~11:58:03 - exactly 30 min idle from 11:28 - one request made"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requester := &fakeRequester{}
			scheduler, err := New(&fakeClock{now: tt.now}, &fakeInventory{servers: []Server{tt.server}}, requester)
			if err != nil {
				t.Fatal(err)
			}

			report := scheduler.Tick(context.Background())
			if report.Err != nil {
				t.Fatalf("tick error: %v", report.Err)
			}

			// Count how many shutdown requests were made for this server
			var count int
			for _, req := range requester.requests {
				if req.ServerID == tt.server.ID {
					count++
				}
			}

			if count != tt.expected {
				t.Errorf("now=%v: got %d requests, want %d. Description: %s",
					tt.now, count, tt.expected, tt.description)
				t.Logf("outcome: %+v", report.Outcomes[0])
			} else {
				t.Logf("now=%v: got %d requests (expected), Description: %s",
					tt.now, count, tt.description)
			}
		})
	}
}

// TestRequesterCallCountsAtWindowBoundaryVsIdleThreshold verifies interaction between
// window boundaries and idle threshold. Even if we're in a decision window, if the server
// hasn't been idle long enough, no shutdown request should be made.
func TestRequesterCallCountsAtWindowBoundaryVsIdleThreshold(t *testing.T) {
	tests := []struct {
		name        string
		idleSince   time.Time
		now         time.Time
		expected    int
		description string
	}{
		// Inside window (58-59m), idle exactly 30 min -> should request shutdown
		{"in-window at idle threshold", at(28), at(58), 1, "In window, idle exactly threshold -> request"},

		// Inside window, but just became idle (not yet at threshold)
		{"in-window, not idle enough", at(29.5), at(58), 0, "In window but only 8.5m idle -> no request"},

		// Just outside window at exact boundary
		{"just-after-window, idle threshold met", at(59.1), at(59.1), 0, "Just after window end (exclusive) -> no request"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := Server{
				ID:           "test-srv-window-idle",
				CreatedAt:    created,
				Idle:         IdleEvidence{Observed: true, IdleSince: tt.idleSince},
				IdleShutdown: 30 * time.Minute,
				Scaling: scalingpolicy.Settings{
					BillingIncrement:             "60m",
					HourlyCost:                   "0.036",
					IgnoreBillingBelowHourlyCost: "0.01",
				},
			}

			requester := &fakeRequester{}
			scheduler, err := New(&fakeClock{now: tt.now}, &fakeInventory{servers: []Server{server}}, requester)
			if err != nil {
				t.Fatal(err)
			}

			report := scheduler.Tick(context.Background())
			if report.Err != nil {
				t.Fatalf("tick error: %v", report.Err)
			}

			var count int
			for _, req := range requester.requests {
				if req.ServerID == server.ID {
					count++
				}
			}

			if count != tt.expected {
				t.Errorf("idleSince=%v, now=%v: got %d requests, want %d. Description: %s",
					tt.idleSince, tt.now, count, tt.expected, tt.description)
				t.Logf("outcome: %+v", report.Outcomes[0])
			} else {
				t.Logf("idleSince=%v, now=%v: got %d requests (expected), Description: %s",
					tt.idleSince, tt.now, tt.expected, tt.description)
			}
		})
	}
}

// TestScaleDownAtExactWindowEnd verifies that ScaleDown returns proper NotBefore at window boundaries.
// The decision window is open-ended: (start, end) exclusive of both endpoints.
func TestScaleDownAtExactWindowEnd(t *testing.T) {
	policy := mustResolve(t, scalingpolicy.Settings{
		BillingIncrement: "60m",
	})

	tests := []struct {
		name        string
		minute      float64
		wantAllowed bool
		wantReason  string
	}{
		// At exact window start (58:00) - half-open interval includes the start point
		{"at minute 58:00 (window start)", 58.0, true, "in_decision_window"},
		// Just past window start enters the decision window
		{"at minute 58:01 (just after window start)", 58.0 + 1/60, true, "in_decision_window"}, // ~58.017 minutes
		// At exact integer minutes for clarity - half-open interval [start, end)
		{"at minute 58:30 (inside window)", 58.5, true, "in_decision_window"},
		{"at minute 59:00 (window end)", 59.0, false, "waiting_for_decision_window"},
		{"at minute 59:30 (after window)", 59.5, false, "waiting_for_decision_window"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now := created.Add(time.Duration(tt.minute * float64(time.Minute)))
			decision := policy.ScaleDown(created, now, at(10), 30*time.Minute)

			if decision.Allowed != tt.wantAllowed {
				t.Errorf("minute %v: Allowed = %v, want %v", tt.minute, decision.Allowed, tt.wantAllowed)
				t.Logf("reason = %q", decision.Reason)
			} else if decision.Reason != tt.wantReason {
				t.Errorf("minute %v: got reason = %q, want %q", tt.minute, decision.Reason, tt.wantReason)
			} else {
				t.Logf("minute %v: Allowed=%v, reason=%q (expected)", tt.minute, decision.Allowed, decision.Reason)
			}
		})
	}
}

// TestInWindowAtExactEndpoints verifies half-open interval behavior at window boundaries.
// The window is [start, end) - inclusive of start, exclusive of end.
func TestInWindowAtExactEndpoints(t *testing.T) {
	policy := mustResolve(t, scalingpolicy.Settings{
		BillingIncrement: "60m",
	})

	tests := []struct {
		name         string
		minute       float64
		wantInWindow bool
		explanation  string
	}{
		{"before window start (57:30)", 57.5, false, "Before window"},
		{"at window start (58:00)", 58.0, true, "At exact start - half-open interval includes endpoint"},
		{"just after window start", 58.1, true, "Inside window (past start)"},
		{"mid window (58:30)", 58.5, true, "Inside decision window"},
		{"at window end (59:00)", 59.0, false, "At exact end - exclusive endpoint"},
		{"after window end (59:30)", 59.5, false, "Outside current window"},
		{"next increment window", 118.5, true, "Inside next billing increment's window"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now := created.Add(time.Duration(tt.minute * float64(time.Minute)))
			got := policy.InWindow(created, now)
			if got != tt.wantInWindow {
				t.Errorf("minute %v: InWindow = %v, want %v. %s", tt.minute, got, tt.wantInWindow, tt.explanation)
			} else {
				t.Logf("minute %v: InWindow = %v (expected) - %s", tt.minute, got, tt.explanation)
			}
		})
	}
}
