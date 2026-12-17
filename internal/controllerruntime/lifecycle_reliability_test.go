package controllerruntime_test

import (
	"context"
	"errors"
	"fmt"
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
	started := time.Now()
	workers := make(chan struct{}, config.Parallel)
	for from := config.First; from < config.First+config.Trials; from += reliabilityBatch(config) {
		if time.Since(started) >= config.MaxDuration {
			t.Logf("stopped starting trials after %s; %d planned trials were not attempted", config.MaxDuration, config.First+config.Trials-from)
			break
		}
		to := min(from+reliabilityBatch(config), config.First+config.Trials)
		for _, record := range runReliabilityBatch(t, config, from, to, workers) {
			report.add(record)
		}
		if report.onlySkipped() {
			t.Log("every trial skipped: the reference stream transport is not available on this platform")
			break
		}
	}
	report.finish(time.Since(started))
	logReliabilityReport(t, report)
	if err := report.write(config.Report); err != nil {
		t.Fatalf("write the reliability report: %v", err)
	}
	if report.onlySkipped() {
		t.Skip("no trial ran on this platform")
	}
}

// reliabilityBatch is how many trials are started together. Batches bound
// the number of waiting test goroutines in a long run.
func reliabilityBatch(c reliabilityConfig) int {
	return c.Parallel * 8
}

// runReliabilityBatch runs trials [from, to) as parallel subtests, at most
// cap(workers) at a time, and returns one record per trial.
func runReliabilityBatch(t *testing.T, c reliabilityConfig, from, to int, workers chan struct{}) []trialRecord {
	records := make([]trialRecord, to-from)
	t.Run(fmt.Sprintf("trials_%d-%d", from, to-1), func(t *testing.T) {
		for index := from; index < to; index++ {
			record := &records[index-from]
			scenario, _ := c.trial(index)
			t.Run(fmt.Sprintf("%d_%s", index, scenario), func(t *testing.T) {
				t.Parallel()
				workers <- struct{}{}
				defer func() { <-workers }()
				runReliabilityTrial(t, c, index, record)
			})
		}
	})
	return records
}

// runReliabilityTrial runs one trial and classifies it, also when a check
// stops it early.
func runReliabilityTrial(t *testing.T, c reliabilityConfig, index int, record *trialRecord) {
	name, random := c.trial(index)
	*record = trialRecord{Index: index, Scenario: name}
	trial := &wakeTrial{t: t, record: record, random: random}
	defer trial.classify()
	reliabilityScenario(name).run(trial)
	trial.checkInvariants()
}

// classify sets the trial's outcome from how its test ended.
func (w *wakeTrial) classify() {
	if w.check != "" && w.t.Failed() {
		w.note(w.check)
	}
	w.record.TimedOut = w.h != nil && errors.Is(w.h.ctx.Err(), context.DeadlineExceeded)
	switch {
	case w.t.Skipped():
		w.record.Outcome = outcomeSkipped
	case w.t.Failed():
		w.record.Outcome = outcomeFailed
	case w.record.Outcome == "":
		w.t.Error("scenario ended without an outcome")
		w.record.Outcome = outcomeFailed
	}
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
