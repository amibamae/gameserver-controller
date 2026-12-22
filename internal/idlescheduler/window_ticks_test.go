package idlescheduler

import (
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/scalingpolicy"
)

// windowTick is one tick of a scheduler that lives across billing windows.
type windowTick struct {
	name      string
	now       time.Time
	release   bool // the previous workflow finished before this tick
	want      Outcome
	requested int // requests submitted so far, this tick included
}

func runWindowTicks(t *testing.T, server Server, ticks []windowTick) {
	t.Helper()
	h := newHarness(t, at(0), server)
	for _, tick := range ticks {
		if tick.release {
			h.scheduler.Release(server.ID)
		}
		h.clock.set(tick.now)
		tick.want.ServerID = server.ID
		if got := h.tickOne(t); got != tick.want {
			t.Fatalf("%s: outcome = %+v, want %+v", tick.name, got, tick.want)
		}
		if got := h.requester.count(); got != tick.requested {
			t.Fatalf("%s: requests = %d, want %d", tick.name, got, tick.requested)
		}
	}
}

// TestOneSchedulerAcrossBillingWindows ticks the same scheduler through two
// paid hours with a window that closes exactly at the end of each hour.
func TestOneSchedulerAcrossBillingWindows(t *testing.T) {
	server := idleServer()
	server.Scaling = scalingpolicy.Settings{DecisionWindowStart: "55m", DecisionWindowEnd: "60m"}
	accepted := Outcome{ShutdownRequested: true, Reason: "in_decision_window"}
	inFlight := Outcome{Reason: ReasonShutdownInFlight}
	waiting := func(notBefore time.Time) Outcome {
		return Outcome{Reason: "waiting_for_decision_window", NotBefore: notBefore}
	}
	runWindowTicks(t, server, []windowTick{
		{name: "before the window", now: at(54), want: waiting(at(55))},
		{name: "window opens", now: at(55), want: accepted, requested: 1},
		{name: "same window again", now: at(56), want: inFlight, requested: 1},
		{name: "60:00 while in flight", now: at(60), want: inFlight, requested: 1},
		{name: "61:00 after release", now: at(61), release: true, want: waiting(at(115)), requested: 1},
		{name: "next window", now: at(115), want: accepted, requested: 2},
		{name: "next window again", now: at(119), want: inFlight, requested: 2},
	})
}

// TestExclusiveCutoffRequestsNothing pins that a scheduler whose first tick
// lands exactly on 60:00 waits for the next window.
func TestExclusiveCutoffRequestsNothing(t *testing.T) {
	server := idleServer()
	server.Scaling = scalingpolicy.Settings{DecisionWindowStart: "55m", DecisionWindowEnd: "60m"}
	runWindowTicks(t, server, []windowTick{
		{name: "60:00", now: at(60), want: Outcome{Reason: "waiting_for_decision_window", NotBefore: at(115)}},
	})
}

// TestCheapServerRequestReachesTheRequester pins that a server which ignores
// the billing window is reported as requested only when the requester was
// called, and only once while that request is outstanding.
func TestCheapServerRequestReachesTheRequester(t *testing.T) {
	server := idleServer()
	server.Scaling = scalingpolicy.Settings{HourlyCost: "0.001", IgnoreBillingBelowHourlyCost: "0.005"}
	runWindowTicks(t, server, []windowTick{
		{name: "idle minimum reached", now: at(40), want: Outcome{ShutdownRequested: true, Reason: "billing_window_not_required"}, requested: 1},
		{name: "still in flight", now: at(41), want: Outcome{Reason: ReasonShutdownInFlight}, requested: 1},
	})
}
