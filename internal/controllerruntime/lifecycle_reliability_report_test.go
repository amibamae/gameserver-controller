package controllerruntime_test

import (
	"encoding/json"
	"math"
	"os"
	"runtime"
	"slices"
	"time"
)

type trialOutcome string

// A trial ends in exactly one outcome. A safe refusal is a fault scenario
// that ended without harm, not a successful player start.
const (
	outcomeSuccess     trialOutcome = "success"
	outcomeSafeRefusal trialOutcome = "safe_refusal"
	outcomeFailed      trialOutcome = "failed"
	outcomeSkipped     trialOutcome = "skipped"
)

// trialRecord is what one trial contributes to the report. An empty Outcome
// means the trial was planned but never attempted.
type trialRecord struct {
	Index      int
	Scenario   string
	Outcome    trialOutcome
	TimedOut   bool
	Retries    int
	Wake       time.Duration
	Violations []string
	Detail     string
	// Killed is where a kill landed in the wake, in the scenario that kills
	// the controller.
	Killed string
}

type durationSummary struct {
	Count int     `json:"count"`
	P50   float64 `json:"p50"`
	P95   float64 `json:"p95"`
	Max   float64 `json:"max"`
}

type scenarioSummary struct {
	Attempted   int             `json:"attempted"`
	Success     int             `json:"success"`
	SafeRefusal int             `json:"safe_refusal"`
	Failed      int             `json:"failed"`
	Skipped     int             `json:"skipped"`
	TimedOut    int             `json:"timed_out"`
	Retries     int             `json:"retries"`
	Killed      map[string]int  `json:"kills_landed,omitempty"`
	WakeMillis  durationSummary `json:"wake_ms"`
	wake        []float64
}

type failureRecord struct {
	Trial      int      `json:"trial"`
	Scenario   string   `json:"scenario"`
	TimedOut   bool     `json:"timed_out,omitempty"`
	Violations []string `json:"violations,omitempty"`
	Detail     string   `json:"detail,omitempty"`
	Repro      string   `json:"repro"`
}

type pendingScenario struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// reliabilityFailureListLimit caps the listed failures. Every failure is
// still counted in the totals.
const reliabilityFailureListLimit = 100

// reliabilityReport is the sanitized summary of one run. It holds counts,
// durations, scenario names, seeds and the build; never paths or secrets.
type reliabilityReport struct {
	Kind           string                      `json:"kind"`
	Evidence       string                      `json:"evidence"`
	Clock          string                      `json:"clock"`
	Revision       string                      `json:"revision"`
	GoVersion      string                      `json:"go_version"`
	Platform       string                      `json:"platform"`
	Seed           uint64                      `json:"seed"`
	FirstTrial     int                         `json:"first_trial"`
	Smoke          bool                        `json:"smoke"`
	Parallel       int                         `json:"parallel"`
	Planned        int                         `json:"planned"`
	Attempted      int                         `json:"attempted"`
	NotAttempted   int                         `json:"not_attempted"`
	Unfinished     []int                       `json:"unfinished_trials"`
	Failing        []int                       `json:"failing_trials"`
	ElapsedSeconds float64                     `json:"elapsed_seconds"`
	TrialsPerMin   float64                     `json:"run_trials_per_minute"`
	Totals         scenarioSummary             `json:"totals"`
	Scenarios      map[string]*scenarioSummary `json:"scenarios"`
	Violations     map[string]int              `json:"invariant_violations"`
	FailuresTotal  int                         `json:"failures_total"`
	Failures       []failureRecord             `json:"failures"`
	Pending        []pendingScenario           `json:"pending_scenarios"`
	config         reliabilityConfig
}

func newReliabilityReport(c reliabilityConfig) *reliabilityReport {
	revision := c.Revision
	if revision == "" {
		revision = "unknown"
	}
	r := &reliabilityReport{
		Kind:     "gsc-lifecycle-reliability/v1",
		Evidence: "simulation: real controller, management API, durable store and runner with scripted adapters; not provider or production evidence",
		Clock:    "wall clock: the wake path has no injectable clock, so durations are scripted-adapter wall time",
		Revision: revision, GoVersion: runtime.Version(), Platform: runtime.GOOS + "/" + runtime.GOARCH,
		Seed: c.Seed, FirstTrial: c.First, Smoke: c.Smoke, Parallel: c.Parallel, Planned: c.Trials,
		Scenarios: map[string]*scenarioSummary{}, Violations: map[string]int{},
		Unfinished: []int{}, Failing: []int{}, Failures: []failureRecord{}, Pending: reliabilityPendingScenarios, config: c,
	}
	// A run that never starts a trial reports all of them as not attempted.
	r.finish(0)
	return r
}

// add counts one trial, whatever its outcome. A trial that was never
// attempted stays in the not attempted count.
func (r *reliabilityReport) add(rec trialRecord) {
	if rec.Outcome == "" {
		return
	}
	r.Attempted++
	summary := r.Scenarios[rec.Scenario]
	if summary == nil {
		summary = &scenarioSummary{}
		r.Scenarios[rec.Scenario] = summary
	}
	summary.count(rec)
	r.Totals.count(rec)
	for _, violation := range rec.Violations {
		r.Violations[violation]++
	}
	if rec.Outcome == outcomeFailed {
		r.addFailure(rec)
	}
}

func (r *reliabilityReport) addFailure(rec trialRecord) {
	r.FailuresTotal++
	if len(r.Failures) == reliabilityFailureListLimit {
		return
	}
	r.Failures = append(r.Failures, failureRecord{Trial: rec.Index, Scenario: rec.Scenario, TimedOut: rec.TimedOut,
		Violations: rec.Violations, Detail: rec.Detail, Repro: r.config.repro(rec.Index, rec.Scenario)})
}

func (s *scenarioSummary) count(rec trialRecord) {
	s.Attempted++
	s.Retries += rec.Retries
	switch rec.Outcome {
	case outcomeSuccess:
		s.Success++
	case outcomeSafeRefusal:
		s.SafeRefusal++
	case outcomeSkipped:
		s.Skipped++
	default:
		s.Failed++
	}
	if rec.TimedOut {
		s.TimedOut++
	}
	if rec.Killed != "" {
		if s.Killed == nil {
			s.Killed = map[string]int{}
		}
		s.Killed[rec.Killed]++
	}
	// Only a successful wake has a duration a player would see. Refusals,
	// failures and timeouts are counted by their outcome instead.
	if rec.Outcome == outcomeSuccess && rec.Wake > 0 {
		s.wake = append(s.wake, float64(rec.Wake.Microseconds())/1000)
	}
}

// onlySkipped reports whether every attempted trial skipped, as on a
// platform without the reference stream transport.
func (r *reliabilityReport) onlySkipped() bool {
	return r.Attempted > 0 && r.Totals.Skipped == r.Attempted
}

// finish computes the totals of the trials so far. It can run after every
// trial. A trial that started but has no result is not attempted, and is
// also listed as unfinished, and as failing if it has failed already.
func (r *reliabilityReport) finish(elapsed time.Duration) {
	slices.SortFunc(r.Failures, func(a, b failureRecord) int { return a.Trial - b.Trial })
	r.NotAttempted = r.Planned - r.Attempted
	r.ElapsedSeconds = math.Round(elapsed.Seconds()*1000) / 1000
	if elapsed > 0 {
		r.TrialsPerMin = math.Round(float64(r.Attempted-r.Totals.Skipped)/elapsed.Minutes()*10) / 10
	}
	for _, summary := range r.Scenarios {
		summary.WakeMillis = summarizeDurations(summary.wake)
	}
	r.Totals.WakeMillis = summarizeDurations(r.Totals.wake)
}

// summarizeDurations returns nearest-rank percentiles of values in
// milliseconds.
func summarizeDurations(values []float64) durationSummary {
	if len(values) == 0 {
		return durationSummary{}
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	rank := func(p float64) float64 {
		return math.Round(sorted[int(math.Ceil(p*float64(len(sorted))))-1]*10) / 10
	}
	return durationSummary{Count: len(sorted), P50: rank(0.50), P95: rank(0.95), Max: rank(1)}
}

// create writes the report before any trial runs. It refuses an existing
// file, so a new run never replaces the report of an earlier one.
func (r *reliabilityReport) create(path string) error {
	if path == "" {
		return nil
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return r.write(path)
}

// write replaces the report with the trials so far. The rename keeps the
// previous report if the run is killed while it writes.
func (r *reliabilityReport) write(path string) error {
	if path == "" {
		return nil
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	partial := path + ".partial"
	if err := os.WriteFile(partial, append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(partial, path)
}

// reliabilityPendingScenarios are lifecycle paths the harness cannot drive
// yet. They are reported separately and never counted as trials or passes.
var reliabilityPendingScenarios = []pendingScenario{
	{"idle_shutdown_and_retirement", "automatic idle shutdown is not on main (#555)"},
	{"pre_delete_restore_check", "the retirement boot test in CORE_DESIGN.md is planned, not implemented"},
	{"proxmox_hosting", "no Proxmox hosting adapter on main"},
	{"lobby_transfer_after_readiness", "Velocity transfer is proved by the Velocity tests, not driven by this harness"},
}
