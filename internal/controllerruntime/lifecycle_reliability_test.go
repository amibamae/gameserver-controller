package controllerruntime_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"testing"
	"time"
)

// TestLifecycleReliability runs seeded lifecycle trials through the normal
// controller: real Build, management API, durable store and runner, with
// the existing scripted process adapters. Each trial is one complete cycle:
// define, provision, stop, verified backup, approved destroy, then a wake
// from that backup under the scenario's faults, checked against the safety
// invariants. With no settings it is the CI smoke suite, one trial of each
// scenario; GSC_RELIABILITY_* settings make it the long run (see
// docs/LIFECYCLE_RELIABILITY.md). These are simulations, not provider or
// production evidence.
func TestLifecycleReliability(t *testing.T) {
	config, err := parseReliabilityConfig(os.Getenv, reliabilityScenarioNames())
	if err != nil {
		t.Fatal(err)
	}
	report := newReliabilityReport(config)
	if err := report.create(config.Report); err != nil {
		t.Fatalf("create the reliability report: %v", err)
	}
	started := time.Now()
	recorder := &reliabilityRecorder{path: config.Report, started: started, report: report}
	run := reliabilityRun{config: config, recorder: recorder, stop: reliabilityStop(t.Deadline, started, config), workers: make(chan struct{}, config.Parallel)}
	for from := config.First; from < config.First+config.Trials && time.Now().Before(run.stop); from += run.batchSize() {
		run.batch(t, from)
		if report.onlySkipped() {
			t.Log("every trial skipped: the reference stream transport is not available on this platform")
			break
		}
	}
	logReliabilityReport(t, report)
	if report.onlySkipped() {
		t.Skip("no trial ran on this platform")
	}
	if report.NotAttempted > 0 {
		t.Errorf("incomplete run: %d of %d planned trials were not attempted", report.NotAttempted, report.Planned)
	}
}

// reliabilityRun is what the trials of one run share. No trial starts at or
// after stop, and at most cap(workers) run at a time.
type reliabilityRun struct {
	config   reliabilityConfig
	recorder *reliabilityRecorder
	stop     time.Time
	workers  chan struct{}
}

// batchSize is how many trials are started together. Batches bound the
// number of waiting test goroutines in a long run.
func (r reliabilityRun) batchSize() int {
	return r.config.Parallel * 8
}

// batch runs the trials from index from as parallel subtests. A trial that
// did not start is not recorded.
func (r reliabilityRun) batch(t *testing.T, from int) {
	to := min(from+r.batchSize(), r.config.First+r.config.Trials)
	t.Run(fmt.Sprintf("trials_%d-%d", from, to-1), func(t *testing.T) {
		for index := from; index < to; index++ {
			scenario, _ := r.config.trial(index)
			t.Run(fmt.Sprintf("%d_%s", index, scenario), func(t *testing.T) {
				t.Parallel()
				r.workers <- struct{}{}
				// Registered first, so the slot is free only after the
				// trial's own cleanup.
				t.Cleanup(func() { <-r.workers })
				if !time.Now().Before(r.stop) {
					t.Skip("not attempted: the run reached its time limit")
				}
				r.trial(t, index, reliabilityScenario(scenario).run, (*wakeTrial).checkInvariants)
			})
		}
	})
}

// trial runs scenario and then checks the invariants, also when the scenario
// stops early. The trial is classified and recorded after its cleanup, so a
// controller that fails to close fails the trial. The checks and the cleanup
// can hang after a failure, so it is reported before each of them.
func (r reliabilityRun) trial(t *testing.T, index int, scenario, check func(*wakeTrial)) {
	if err := r.recorder.begin(index); err != nil {
		t.Fatal(err)
	}
	name, random := r.config.trial(index)
	record := &trialRecord{Index: index, Scenario: name}
	failing := func() {
		if err := r.recorder.failing(index); err != nil {
			t.Error(err)
		}
	}
	trial := &wakeTrial{t: t, record: record, random: random, round: index / len(r.config.scenarios), failing: failing}
	t.Cleanup(func() {
		trial.classify()
		if err := r.recorder.end(*record); err != nil {
			t.Error(err)
		}
	})
	reportFailure := func() {
		if t.Failed() {
			failing()
		}
	}
	defer reportFailure()
	defer check(trial)
	defer reportFailure()
	scenario(trial)
}

// classify sets the trial's outcome from how its test ended.
func (w *wakeTrial) classify() {
	w.record.TimedOut = w.t.Failed() && w.h != nil && errors.Is(w.h.ctx.Err(), context.DeadlineExceeded)
	switch {
	case w.t.Failed():
		w.record.Outcome = outcomeFailed
	case w.t.Skipped():
		w.record.Outcome = outcomeSkipped
	case w.record.Outcome == "":
		w.t.Error("scenario ended without an outcome")
		w.record.Outcome = outcomeFailed
	}
}

// during runs assert, which stops the test when it fails, as the reference
// helpers do. A stop counts against invariant.
func (w *wakeTrial) during(invariant string, assert func()) {
	finished := false
	defer func() {
		if !finished {
			w.note(invariant)
		}
	}()
	assert()
	finished = true
}

func logReliabilityReport(t *testing.T, r *reliabilityReport) {
	t.Helper()
	t.Logf("%s (%s); seed %d from trial %d; %d planned, %d attempted, %d not attempted; %.1f run (not skipped) trials/min over %.1fs with %d workers",
		r.Kind, r.Evidence, r.Seed, r.FirstTrial, r.Planned, r.Attempted, r.NotAttempted, r.TrialsPerMin, r.ElapsedSeconds, r.Parallel)
	names := make([]string, 0, len(r.Scenarios))
	for name := range r.Scenarios {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range append(names, "TOTAL") {
		s := r.Scenarios[name]
		if name == "TOTAL" {
			s = &r.Totals
		}
		t.Logf("%-34s attempted %5d  success %5d  safe_refusal %5d  failed %3d  skipped %5d  timed_out %3d  retries %5d  wake_ms p50 %.0f p95 %.0f max %.0f",
			name, s.Attempted, s.Success, s.SafeRefusal, s.Failed, s.Skipped, s.TimedOut, s.Retries, s.WakeMillis.P50, s.WakeMillis.P95, s.WakeMillis.Max)
	}
	for _, moment := range slices.Sorted(maps.Keys(r.Totals.Killed)) {
		t.Logf("kills landed %s: %d", moment, r.Totals.Killed[moment])
	}
	for invariant, count := range r.Violations {
		t.Logf("invariant violated: %s x%d", invariant, count)
	}
	for _, failure := range r.Failures {
		t.Logf("failed trial %d (%s): %s", failure.Trial, failure.Scenario, failure.Repro)
	}
	for _, pending := range r.Pending {
		t.Logf("pending, not counted: %s (%s)", pending.Name, pending.Reason)
	}
}
