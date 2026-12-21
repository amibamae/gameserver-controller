package controllerruntime_test

import (
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	runtime "github.com/amibamae/gameserver-controller/internal/controllerruntime"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

func TestKillTargetsCoverEveryCallStartingWithTheCreate(t *testing.T) {
	calls := runtime.ManagementReferenceWakeCalls()
	if got := killTarget(0); got != "hosting.instance.create" {
		t.Fatalf("smoke kill target = %q, want the VM create", got)
	}
	seen := map[string]bool{}
	for round := range len(calls) + 1 {
		seen[killTarget(round)] = true
	}
	if len(seen) != len(calls)+1 || !seen[""] {
		t.Fatalf("kill targets of %d rounds = %v, want each call and none", len(calls)+1, seen)
	}
}

func TestKillOffsetKeepsTheSmokeKillWithinItsCall(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	var latest time.Duration
	for range 1000 {
		if smoke := killOffset(0, random); smoke >= killedCallDelay/4 {
			t.Fatalf("smoke kill after %s, want before %s", smoke, killedCallDelay/4)
		}
		latest = max(latest, killOffset(1, random))
	}
	if latest <= killedCallDelay || latest >= killJitter {
		t.Fatalf("latest kill after %s, want between %s and %s", latest, killedCallDelay, killJitter)
	}
}

func TestHeldAtKilledCallAcceptsOnlyAHoldAtTheKilledWrite(t *testing.T) {
	const install, inspect = "game.install", "game.restore.inspect"
	step := func(capability string, status protocolstate.StepStatus) store.OperationStep {
		return store.OperationStep{CapabilityName: capability, Status: status}
	}
	held := []store.OperationStep{step("hosting.instance.create", protocolstate.StepSucceeded),
		step(install, protocolstate.StepOutcomeUnknown), step(inspect, protocolstate.StepPending)}
	for name, test := range map[string]struct {
		status protocolstate.OperationStatus
		lock   string
		killed string
		steps  []store.OperationStep
		want   string
	}{
		"held":          {protocolstate.OperationNeedsOperator, "op", install, held, ""},
		"failed":        {protocolstate.OperationFailed, "", install, held, "unfinished wake ended failed, want needs_operator"},
		"lock released": {protocolstate.OperationNeedsOperator, "", install, held, `the server lock of held wake op belongs to ""`},
		"other call": {protocolstate.OperationNeedsOperator, "op", "game.restore", held,
			`wake is held at game.install (outcome_unknown), but was killed at "game.restore"`},
		"between calls": {protocolstate.OperationNeedsOperator, "op", "", held,
			`wake is held at game.install (outcome_unknown), but was killed at ""`},
		"held read": {protocolstate.OperationNeedsOperator, "op", inspect, []store.OperationStep{step(inspect, protocolstate.StepOutcomeUnknown)},
			`wake is held at game.restore.inspect (outcome_unknown), which only reads`},
		"failed step": {protocolstate.OperationNeedsOperator, "op", install, []store.OperationStep{step(install, protocolstate.StepFailed)},
			`wake is held at game.install (failed), but was killed at "game.install"`},
		"all done": {protocolstate.OperationNeedsOperator, "op", install, held[:1], "wake op is held with every step done"},
	} {
		t.Run(name, func(t *testing.T) {
			record := store.OperationRecord{OperationID: "op", Status: test.status, Steps: test.steps}
			got := errorText(heldAtKilledCall(record, test.lock, test.killed, runtime.ManagementReferenceWakeCalls()))
			if got != test.want {
				t.Fatalf("error = %q, want %q", got, test.want)
			}
		})
	}
}

func TestRepeatedWriteIgnoresReadsAndEarlierCalls(t *testing.T) {
	calls := runtime.ManagementReferenceWakeCalls()
	before := map[string]int{"game.install": 1}
	after := map[string]int{"game.install": 2, "game.restore": 1, "game.restore.inspect": 2}
	if err := repeatedWrite(calls, false, before, after); err != nil {
		t.Fatalf("a repeated read was refused: %v", err)
	}
	after["game.install"] = 3
	if got := errorText(repeatedWrite(calls, false, before, after)); got != "game.install was called 2 times for one wake, want at most 1" {
		t.Fatalf("error = %q, want the repeated install", got)
	}
}

func TestProvedRestartNeedsTheKillAtTheStartSuccessAndTheOrder(t *testing.T) {
	blind := []string{"execution.unit.create", unitStartCall, unitStartCall, "execution.unit.inspect", "execution.unit.inspect"}
	for _, test := range []struct {
		killedAt  string
		succeeded bool
		calls     []string
		want      bool
	}{
		{unitStartCall, true, provedRestart, true},
		{"execution.unit.create", true, provedRestart, false},
		{unitStartCall, false, provedRestart, false},
		{unitStartCall, true, blind, false},
		{unitStartCall, true, append(slices.Clone(provedRestart), "execution.unit.inspect"), false},
	} {
		if got := provedRestartOf(test.killedAt, test.succeeded, test.calls); got != test.want {
			t.Errorf("killed at %s, succeeded %t, calls %v: got %t, want %t", test.killedAt, test.succeeded, test.calls, got, test.want)
		}
	}
}

func TestRepeatedWriteAllowsOneProvedRestart(t *testing.T) {
	for _, test := range []struct {
		starts    int
		restarted bool
		want      string
	}{
		{1, false, ""},
		{2, true, ""},
		{2, false, "execution.unit.start was called 2 times for one wake, want at most 1"},
		{3, true, "execution.unit.start was called 3 times for one wake, want at most 2"},
	} {
		after := map[string]int{unitStartCall: test.starts}
		if got := errorText(repeatedWrite(runtime.ManagementReferenceWakeCalls(), test.restarted, nil, after)); got != test.want {
			t.Errorf("%d starts, restarted %t: error = %q, want %q", test.starts, test.restarted, got, test.want)
		}
	}
}

func TestReliabilityReportCountsWhereKillsLanded(t *testing.T) {
	r := newReliabilityReport(reliabilityConfig{Trials: 4, scenarios: []string{"a"}})
	for index, killed := range []string{"during game.install", "during game.install", "before acceptance", ""} {
		r.add(trialRecord{Index: index, Scenario: "a", Outcome: outcomeSuccess, Killed: killed})
	}
	got := r.Scenarios["a"].Killed
	if len(got) != 2 || got["during game.install"] != 2 || got["before acceptance"] != 1 {
		t.Fatalf("kills landed = %v, want 2 during game.install and 1 before acceptance", got)
	}
}
