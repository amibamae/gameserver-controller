package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
)

// printedFailures is how many failed trials the summary lists. The batch
// reports list up to 100 each and count them all.
const printedFailures = 20

// reportKind is the report format of TestLifecycleReliability.
const reportKind = "gsc-lifecycle-reliability/v1"

// report is what this command reads from one batch report.
type report struct {
	Kind          string            `json:"kind"`
	Revision      string            `json:"revision"`
	Seed          uint64            `json:"seed"`
	FirstTrial    int               `json:"first_trial"`
	Planned       int               `json:"planned"`
	Attempted     int               `json:"attempted"`
	NotAttempted  int               `json:"not_attempted"`
	Unfinished    []int             `json:"unfinished_trials"`
	Failing       []int             `json:"failing_trials"`
	TrialsPerMin  float64           `json:"run_trials_per_minute"`
	Totals        counts            `json:"totals"`
	Scenarios     map[string]counts `json:"scenarios"`
	Violations    map[string]int    `json:"invariant_violations"`
	FailuresTotal int               `json:"failures_total"`
	Failures      []failure         `json:"failures"`
}

type counts struct {
	Attempted   int `json:"attempted"`
	Success     int `json:"success"`
	SafeRefusal int `json:"safe_refusal"`
	Failed      int `json:"failed"`
	Skipped     int `json:"skipped"`
	TimedOut    int `json:"timed_out"`
	Retries     int `json:"retries"`
}

type failure struct {
	Trial    int    `json:"trial"`
	Scenario string `json:"scenario"`
	Repro    string `json:"repro"`
}

// readReport reads one report. The harness creates the file empty and
// writes it before its first trial, so an empty one counts as missing.
func readReport(path string) (report, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return report{}, fmt.Errorf("read a batch report: %w", err)
	}
	if len(data) == 0 {
		return report{}, fs.ErrNotExist
	}
	var r report
	if err := json.Unmarshal(data, &r); err != nil {
		return report{}, fmt.Errorf("read batch report %s: %w", path, err)
	}
	if err := r.consistent(); err != nil {
		return report{}, fmt.Errorf("batch report %s contradicts itself: %w", path, err)
	}
	return r, nil
}

// consistent checks that the counts add up, so no trial can be lost or
// counted twice inside a report.
func (r report) consistent() error {
	var sum counts
	for name, c := range r.Scenarios {
		if !c.balanced() {
			return fmt.Errorf("the outcomes of scenario %s do not add up to its %d attempted trials", name, c.Attempted)
		}
		sum.add(c)
	}
	for _, check := range []struct {
		what      string
		got, want int
	}{
		{"attempted and not attempted trials", r.Attempted + r.NotAttempted, r.Planned},
		{"not attempted trials below zero", min(r.NotAttempted, 0), 0},
		{"attempted trials in the totals", r.Totals.Attempted, r.Attempted},
		{"failures", r.FailuresTotal, r.Totals.Failed},
	} {
		if check.got != check.want {
			return fmt.Errorf("%d %s, want %d", check.got, check.what, check.want)
		}
	}
	if sum != r.Totals {
		return fmt.Errorf("the scenarios add up to %+v, not to the totals %+v", sum, r.Totals)
	}
	return nil
}

// balanced reports whether every attempted trial has exactly one outcome.
func (c counts) balanced() bool {
	lowest := min(c.Attempted, c.Success, c.SafeRefusal, c.Failed, c.Skipped, c.TimedOut, c.Retries)
	return lowest >= 0 && c.Success+c.SafeRefusal+c.Failed+c.Skipped == c.Attempted
}

// matches refuses a report of another run, so results of two revisions,
// seeds or batch sizes are never added together.
func (r report) matches(revision string, seed uint64, b batch) error {
	if r.Kind != reportKind {
		return fmt.Errorf("batch %d has report format %q, want %q", b.First, r.Kind, reportKind)
	}
	if r.Revision != revision {
		return fmt.Errorf("batch %d ran at revision %s, not %s; check that revision out or use another -dir", b.First, r.Revision, revision)
	}
	if r.Seed != seed {
		return fmt.Errorf("batch %d ran with seed %d, not %d; use the same seed or another -dir", b.First, r.Seed, seed)
	}
	if r.FirstTrial != b.First || r.Planned != b.Trials {
		return fmt.Errorf("batch %d holds %d trials from %d, not %d from %d; use the same -trials and -batch or another -dir",
			b.First, r.Planned, r.FirstTrial, b.Trials, b.First)
	}
	return nil
}

// failed counts the trials that failed, also the ones that were cut off
// after they had failed.
func (r report) failed() int {
	return r.Totals.Failed + len(r.Failing)
}

// complete reports whether every planned trial ran. A skipped trial did not.
func (r report) complete() bool {
	return r.Attempted == r.Planned && r.NotAttempted == 0 && r.Totals.Skipped == 0
}

func (c *counts) add(other counts) {
	c.Attempted += other.Attempted
	c.Success += other.Success
	c.SafeRefusal += other.SafeRefusal
	c.Failed += other.Failed
	c.Skipped += other.Skipped
	c.TimedOut += other.TimedOut
	c.Retries += other.Retries
}

// summary adds up the attempts of a run. Each batch counts once, by its
// first finished attempt, or its last one while none has finished. All other
// attempts are listed as extra, and their failures still fail the run.
type summary struct {
	planned    int
	totals     counts
	extra      counts
	scenarios  map[string]counts
	violations map[string]int
	failures   []failure
	cutOff     []int
	extras     []attempt
}

func summarize(planned int, attempts []attempt) summary {
	s := summary{planned: planned, scenarios: map[string]counts{}, violations: map[string]int{}}
	counted := map[int]attempt{}
	for _, a := range attempts {
		if previous, ok := counted[a.batch.First]; !ok || !previous.finished() {
			counted[a.batch.First] = a
		}
	}
	for _, a := range attempts {
		s.addFindings(a)
		if counted[a.batch.First].number != a.number {
			s.extra.add(a.report.Totals)
			s.extras = append(s.extras, a)
			continue
		}
		s.totals.add(a.report.Totals)
		for name, c := range a.report.Scenarios {
			sum := s.scenarios[name]
			sum.add(c)
			s.scenarios[name] = sum
		}
	}
	return s
}

// addFindings records what must never be lost, whichever attempt counts.
func (s *summary) addFindings(a attempt) {
	for invariant, count := range a.report.Violations {
		s.violations[invariant] += count
	}
	s.failures = append(s.failures, a.report.Failures...)
	s.cutOff = append(s.cutOff, a.report.Failing...)
}

// problem is why the run is not a pass, or nil.
func (s summary) problem() error {
	failed := s.totals.Failed + s.extra.Failed + len(s.cutOff)
	var violations int
	for _, count := range s.violations {
		violations += count
	}
	switch {
	case failed > 0 || violations > 0:
		return fmt.Errorf("%d trials failed, with %d invariant violations", failed, violations)
	case s.totals.Attempted != s.planned:
		return fmt.Errorf("the run is incomplete: %d of %d trials attempted", s.totals.Attempted, s.planned)
	}
	return nil
}

func (r runner) print(attempts []attempt) summary {
	s := summarize(r.Trials, attempts)
	fmt.Fprintf(r.out, "\nsimulation with scripted adapters, not provider or production evidence\nrevision %s, seed %d\n", r.revision, r.Seed)
	fmt.Fprintf(r.out, "%-34s %9s %9s %12s %7s %8s %9s %8s\n", "scenario", "attempted", "success", "safe_refusal", "failed", "skipped", "timed_out", "retries")
	for _, name := range slices.Sorted(maps.Keys(s.scenarios)) {
		r.printCounts(name, s.scenarios[name])
	}
	r.printCounts("TOTAL", s.totals)
	fmt.Fprintf(r.out, "planned %d, not attempted %d\n", s.planned, s.planned-s.totals.Attempted)
	for _, a := range s.extras {
		fmt.Fprintf(r.out, "extra attempt, not in the total: batch %d attempt %d, ending %s, attempted %d, failed %d, cut off while running %d %v\n",
			a.batch.First, a.number, cmp.Or(a.ending, "unknown"), a.report.Attempted, a.report.failed(), len(a.report.Unfinished), a.report.Unfinished)
	}
	for _, name := range slices.Sorted(maps.Keys(s.violations)) {
		fmt.Fprintf(r.out, "invariant violated: %s x%d\n", name, s.violations[name])
	}
	for _, index := range s.cutOff {
		fmt.Fprintf(r.out, "failed trial %d was cut off before its result; see its batch log\n", index)
	}
	for _, f := range s.failures[:min(len(s.failures), printedFailures)] {
		fmt.Fprintf(r.out, "failed trial %d (%s): %s\n", f.Trial, f.Scenario, f.Repro)
	}
	if more := s.totals.Failed + s.extra.Failed - printedFailures; more > 0 {
		fmt.Fprintf(r.out, "%d more failed trials; see the batch reports\n", more)
	}
	return s
}

func (r runner) printCounts(name string, c counts) {
	fmt.Fprintf(r.out, "%-34s %9d %9d %12d %7d %8d %9d %8d\n", name, c.Attempted, c.Success, c.SafeRefusal, c.Failed, c.Skipped, c.TimedOut, c.Retries)
}
