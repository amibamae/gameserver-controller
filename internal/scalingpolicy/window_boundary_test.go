package scalingpolicy

import (
	"testing"
	"time"
)

// TestDecisionWindowEndIsExclusive uses a window that runs to the end of the
// paid hour, so 60:00 already belongs to the next increment. A closed window
// must report the next increment's window start, for both directions.
func TestDecisionWindowEndIsExclusive(t *testing.T) {
	policy := mustResolve(t, Settings{DecisionWindowStart: "55m", DecisionWindowEnd: "60m"})
	tests := []struct {
		name      string
		now       time.Time
		allowed   bool
		notBefore time.Time
	}{
		{"just before the window", at(55).Add(-time.Nanosecond), false, at(55)},
		{"window start", at(55), true, time.Time{}},
		{"last instant of the hour", at(60).Add(-time.Nanosecond), true, time.Time{}},
		{"exactly 60:00", at(60), false, at(115)},
		{"one second late", at(60).Add(time.Second), false, at(115)},
		{"second window start", at(115), true, time.Time{}},
		{"exactly 120:00", at(120), false, at(175)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want := Decision{Allowed: true, Reason: "in_decision_window"}
			if !tt.allowed {
				want = Decision{NotBefore: tt.notBefore, Reason: "waiting_for_decision_window"}
			}
			if got := policy.ScaleDown(created, tt.now, at(10), 15*time.Minute); got != want {
				t.Errorf("ScaleDown = %+v, want %+v", got, want)
			}
			if got := policy.ScaleUp(true, created, tt.now); got != want {
				t.Errorf("ScaleUp = %+v, want %+v", got, want)
			}
		})
	}
}

// TestIdleMinimumEndingAfterTheWindowWaitsForTheNextOne covers an idle
// minimum that is reached between the window's end and the end of the hour.
// The server may not be shut down at that moment, so the reported time must
// be the next window, not the end of the idle minimum.
func TestIdleMinimumEndingAfterTheWindowWaitsForTheNextOne(t *testing.T) {
	policy := mustResolve(t, Settings{})
	for name, idleEnd := range map[string]float64{"window end": 59, "after the window": 59.5} {
		t.Run(name, func(t *testing.T) {
			got := policy.ScaleDown(created, at(50), at(idleEnd-30), 30*time.Minute)
			want := Decision{NotBefore: at(118), Reason: "not_idle_long_enough"}
			if got != want {
				t.Fatalf("ScaleDown = %+v, want %+v", got, want)
			}
		})
	}
}
