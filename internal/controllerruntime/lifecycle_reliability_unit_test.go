package controllerruntime_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

func reliabilityEnv(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func TestReliabilityConfigDefaultsToTheSmokeSuite(t *testing.T) {
	c, err := parseReliabilityConfig(reliabilityEnv(nil), []string{"a", "b", "c"})
	if err != nil {
		t.Fatal(err)
	}
	c.scenarios = nil
	if want := (reliabilityConfig{Smoke: true, Trials: 3, Seed: 1, Parallel: 2, MaxDuration: 8 * time.Minute}); !reflect.DeepEqual(c, want) {
		t.Fatalf("default config = %+v, want %+v", c, want)
	}
}

func TestReliabilityConfigReadsALongRun(t *testing.T) {
	c, err := parseReliabilityConfig(reliabilityEnv(map[string]string{reliabilityTrialsEnv: "30000", reliabilitySeedEnv: "18446744073709551615",
		reliabilityFirstEnv: "7", reliabilityParallelEnv: "16", reliabilityDurationEnv: "24h", reliabilityScenarioEnv: "b"}), []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	c.scenarios = nil
	want := reliabilityConfig{Trials: 30000, Seed: 18446744073709551615, First: 7, Parallel: 16, MaxDuration: 24 * time.Hour, Scenario: "b"}
	if !reflect.DeepEqual(c, want) {
		t.Fatalf("long-run config = %+v, want %+v", c, want)
	}
}

func TestReliabilityConfigRejectsOutOfBoundsSettings(t *testing.T) {
	cases := []struct{ name, value, want string }{
		{reliabilitySeedEnv, "-1", `GSC_RELIABILITY_SEED must be an unsigned 64-bit integer, got "-1"`},
		{reliabilityTrialsEnv, "0", `GSC_RELIABILITY_TRIALS must be an integer from 1 to 1000000, got "0"`},
		{reliabilityTrialsEnv, "1000001", `GSC_RELIABILITY_TRIALS must be an integer from 1 to 1000000, got "1000001"`},
		{reliabilityFirstEnv, "-1", `GSC_RELIABILITY_FIRST must be an integer from 0 to 1000000000, got "-1"`},
		{reliabilityParallelEnv, "17", `GSC_RELIABILITY_PARALLEL must be an integer from 1 to 16, got "17"`},
		{reliabilityParallelEnv, "two", `GSC_RELIABILITY_PARALLEL must be an integer from 1 to 16, got "two"`},
		{reliabilityDurationEnv, "500ms", `GSC_RELIABILITY_MAX_DURATION must be a duration from 1s to 24h0m0s, got "500ms"`},
		{reliabilityDurationEnv, "25h", `GSC_RELIABILITY_MAX_DURATION must be a duration from 1s to 24h0m0s, got "25h"`},
		{reliabilityDurationEnv, "soon", `GSC_RELIABILITY_MAX_DURATION must be a duration from 1s to 24h0m0s, got "soon"`},
		{reliabilityReportEnv, "report.json", `GSC_RELIABILITY_REPORT must be an absolute path, got "report.json"`},
		{reliabilityScenarioEnv, "nope", `GSC_RELIABILITY_SCENARIO "nope" is not one of: a, b`},
	}
	for _, tc := range cases {
		_, err := parseReliabilityConfig(reliabilityEnv(map[string]string{tc.name: tc.value}), []string{"a", "b"})
		if err == nil || err.Error() != tc.want {
			t.Errorf("%s=%q: error %v, want %q", tc.name, tc.value, err, tc.want)
		}
	}
}

func TestReliabilityTrialsDependOnlyOnSeedAndIndex(t *testing.T) {
	c := reliabilityConfig{Seed: 42, scenarios: []string{"a", "b", "c"}}
	scenario, first := c.trial(4)
	again, second := c.trial(4)
	if scenario != "b" || again != "b" || first.Uint64() != second.Uint64() {
		t.Fatalf("trial 4 = %s and %s with differing draws, want b twice with the same draws", scenario, again)
	}
	_, other := c.trial(5)
	_, repeat := c.trial(4)
	if other.Uint64() == repeat.Uint64() {
		t.Fatal("trials 4 and 5 drew the same first value")
	}
	c.Scenario = "c"
	if filtered, _ := c.trial(4); filtered != "c" {
		t.Fatalf("filtered trial = %s, want c", filtered)
	}
	want := "GSC_RELIABILITY_SEED=42 GSC_RELIABILITY_FIRST=4 GSC_RELIABILITY_TRIALS=1 GSC_RELIABILITY_SCENARIO=b go test ./internal/controllerruntime -run '^TestLifecycleReliability$' -count=1 -v"
	if got := c.repro(4, "b"); got != want {
		t.Fatalf("repro = %q, want %q", got, want)
	}
}

func TestReliabilityReportCountsEveryAttemptedTrial(t *testing.T) {
	r := newReliabilityReport(reliabilityConfig{Seed: 3, Trials: 6, scenarios: []string{"a", "b"}})
	for _, rec := range []trialRecord{
		{Index: 0, Scenario: "a", Outcome: outcomeSuccess, Retries: 2, Wake: 100 * time.Millisecond},
		{Index: 1, Scenario: "b", Outcome: outcomeSafeRefusal, Wake: 300 * time.Millisecond},
		{Index: 2, Scenario: "a", Outcome: outcomeFailed, TimedOut: true},
		{Index: 3, Scenario: "b", Outcome: outcomeFailed, Violations: []string{"one_instance_per_wake", "expected_outcome"}, Detail: "held create"},
		{Index: 4, Scenario: "a", Outcome: outcomeSkipped},
		{}, // planned, never attempted
	} {
		r.add(rec)
	}
	r.finish(time.Second)
	r.finish(time.Minute)
	want := map[string]scenarioSummary{
		"total": {Attempted: 5, Success: 1, SafeRefusal: 1, Failed: 2, Skipped: 1, TimedOut: 1, Retries: 2, WakeMillis: durationSummary{Count: 1, P50: 100, P95: 100, Max: 100}},
		"a":     {Attempted: 3, Success: 1, Failed: 1, Skipped: 1, TimedOut: 1, Retries: 2, WakeMillis: durationSummary{Count: 1, P50: 100, P95: 100, Max: 100}},
		"b":     {Attempted: 2, SafeRefusal: 1, Failed: 1},
	}
	for name, summary := range map[string]scenarioSummary{"total": r.Totals, "a": *r.Scenarios["a"], "b": *r.Scenarios["b"]} {
		summary.wake = nil
		if !reflect.DeepEqual(summary, want[name]) {
			t.Errorf("%s = %+v, want %+v", name, summary, want[name])
		}
	}
	if r.Attempted != 5 || r.NotAttempted != 1 || r.TrialsPerMin != 4 {
		t.Fatalf("attempted %d, not attempted %d, %.1f/min; want 5, 1 and 4/min without the skipped trial", r.Attempted, r.NotAttempted, r.TrialsPerMin)
	}
	if violations := map[string]int{"one_instance_per_wake": 1, "expected_outcome": 1}; !reflect.DeepEqual(r.Violations, violations) || r.onlySkipped() {
		t.Fatalf("violations %v, want %v", r.Violations, violations)
	}
	listed := failureRecord{Trial: 3, Scenario: "b", Violations: []string{"one_instance_per_wake", "expected_outcome"}, Detail: "held create", Repro: r.config.repro(3, "b")}
	if r.FailuresTotal != 2 || len(r.Failures) != 2 || !reflect.DeepEqual(r.Failures[1], listed) {
		t.Fatalf("%d failures, listed %+v", r.FailuresTotal, r.Failures)
	}
	if !strings.Contains(listed.Repro, "GSC_RELIABILITY_FIRST=3 ") {
		t.Fatalf("repro %q does not name trial 3", listed.Repro)
	}
}

func TestReliabilityReportCapsTheFailureList(t *testing.T) {
	r := newReliabilityReport(reliabilityConfig{Trials: 101, scenarios: []string{"a"}})
	for i := range 101 {
		r.add(trialRecord{Index: i, Scenario: "a", Outcome: outcomeFailed})
	}
	if r.FailuresTotal != 101 || len(r.Failures) != reliabilityFailureListLimit || r.Totals.Failed != 101 {
		t.Fatalf("failures total %d, listed %d, counted %d", r.FailuresTotal, len(r.Failures), r.Totals.Failed)
	}
	skipped := newReliabilityReport(reliabilityConfig{Trials: 1, scenarios: []string{"a"}})
	skipped.add(trialRecord{Scenario: "a", Outcome: outcomeSkipped})
	if !skipped.onlySkipped() {
		t.Fatal("a run of only skipped trials was not reported as such")
	}
}

func TestReliabilityReportNeverReplacesAnEarlierRun(t *testing.T) {
	path := filepath.Join(t.TempDir(), "report.json")
	r := newReliabilityReport(reliabilityConfig{Trials: 2, scenarios: []string{"a"}})
	if err := r.create(path); err != nil {
		t.Fatal(err)
	}
	if got := readReliabilityReport(t, path); got.Attempted != 0 || got.NotAttempted != 2 {
		t.Fatalf("new report: attempted %d, not attempted %d; want 0 and 2", got.Attempted, got.NotAttempted)
	}
	r.add(trialRecord{Scenario: "a", Outcome: outcomeSuccess})
	r.finish(time.Second)
	if err := r.write(path); err != nil {
		t.Fatal(err)
	}
	if err := r.create(path); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("second run on the same report: %v, want it refused", err)
	}
	if got := readReliabilityReport(t, path); got.Attempted != 1 || got.NotAttempted != 1 {
		t.Fatalf("kept report: attempted %d, not attempted %d; want 1 and 1", got.Attempted, got.NotAttempted)
	}
}

// A killed run must keep each finished trial, above all a failed one, and
// name the trials it cut off.
func TestReliabilityRecorderWritesEachTrialAsItEnds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "report.json")
	recorder := &reliabilityRecorder{path: path, started: time.Now(),
		report: newReliabilityReport(reliabilityConfig{Trials: 3, scenarios: []string{"a"}})}
	for _, index := range []int{1, 0, 2} {
		if err := recorder.begin(index); err != nil {
			t.Fatal(err)
		}
	}
	for _, record := range []trialRecord{{Index: 2, Scenario: "a", Outcome: outcomeFailed}, {Index: 1, Scenario: "a", Outcome: outcomeFailed}} {
		if err := recorder.end(record); err != nil {
			t.Fatal(err)
		}
	}
	got := readReliabilityReport(t, path)
	summary := fmt.Sprintf("%d failed, %d attempted, %d not attempted, unfinished %v", got.Totals.Failed, got.Attempted, got.NotAttempted, got.Unfinished)
	if want := "2 failed, 2 attempted, 1 not attempted, unfinished [0]"; summary != want {
		t.Fatalf("report = %s; want %s", summary, want)
	}
	if len(got.Failures) != 2 || got.Failures[0].Trial != 1 {
		t.Fatalf("failures = %+v, want trials 1 and 2 in order", got.Failures)
	}
}

// A trial that failed and then hangs is never classified, so its failure
// must be in the report before that.
func TestReliabilityTrialReportsAViolationWhileItRuns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "report.json")
	recorder := &reliabilityRecorder{path: path, started: time.Now(),
		report: newReliabilityReport(reliabilityConfig{Trials: 2, scenarios: []string{"a"}})}
	if err := recorder.begin(1); err != nil {
		t.Fatal(err)
	}
	trial := &wakeTrial{t: t, record: &trialRecord{Index: 1, Scenario: "a"}, failing: func() {
		if err := recorder.failing(1); err != nil {
			t.Fatal(err)
		}
	}}
	trial.note("one_instance_per_wake")
	trial.note("no_unauthorized_destroy")
	if got := readReliabilityReport(t, path); !slices.Equal(got.Failing, []int{1}) || !slices.Equal(got.Unfinished, []int{1}) {
		t.Fatalf("failing %v, unfinished %v; want trial 1 in both", got.Failing, got.Unfinished)
	}
	if err := recorder.end(trialRecord{Index: 1, Scenario: "a", Outcome: outcomeFailed}); err != nil {
		t.Fatal(err)
	}
	if got := readReliabilityReport(t, path); len(got.Failing) != 0 || got.Totals.Failed != 1 {
		t.Fatalf("failing %v, failed %d; want none and 1", got.Failing, got.Totals.Failed)
	}
}

func TestReliabilityRecorderReportsAFailedWrite(t *testing.T) {
	recorder := &reliabilityRecorder{path: filepath.Join(t.TempDir(), "missing", "report.json"), started: time.Now(),
		report: newReliabilityReport(reliabilityConfig{Trials: 1, scenarios: []string{"a"}})}
	if err := recorder.begin(0); !errors.Is(err, fs.ErrNotExist) || !strings.HasPrefix(err.Error(), "write the reliability report: ") {
		t.Fatalf("error = %v, want the failed write", err)
	}
}

func readReliabilityReport(t *testing.T, path string) reliabilityReport {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var report reliabilityReport
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	return report
}

func TestReliabilityReportOfARunThatNeverStartsIsIncomplete(t *testing.T) {
	r := newReliabilityReport(reliabilityConfig{Trials: 100, scenarios: []string{"a"}})
	if r.Attempted != 0 || r.NotAttempted != 100 {
		t.Fatalf("attempted %d, not attempted %d; want 0 and 100", r.Attempted, r.NotAttempted)
	}
}

func TestReliabilityStopLeavesTimeToReport(t *testing.T) {
	started := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	deadline := func(after time.Duration) func() (time.Time, bool) {
		return func() (time.Time, bool) { return started.Add(after), after > 0 }
	}
	cases := []struct {
		name     string
		deadline time.Duration
		config   reliabilityConfig
		want     time.Duration
	}{
		{"maximum duration first", 3 * time.Hour, reliabilityConfig{MaxDuration: 2 * time.Hour}, 2 * time.Hour},
		{"test deadline first", time.Hour, reliabilityConfig{MaxDuration: 2 * time.Hour}, 58 * time.Minute},
		{"no test deadline", 0, reliabilityConfig{MaxDuration: 2 * time.Hour}, 2 * time.Hour},
		{"test deadline inside the margin", time.Minute, reliabilityConfig{MaxDuration: 2 * time.Hour}, -time.Minute},
		{"smoke suite", 5 * time.Minute, reliabilityConfig{MaxDuration: 8 * time.Minute, Smoke: true}, 8 * time.Minute},
	}
	for _, tc := range cases {
		if got := reliabilityStop(deadline(tc.deadline), started, tc.config).Sub(started); got != tc.want {
			t.Errorf("%s: stop after %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestHeldWakeCallsCoverEveryInterruption(t *testing.T) {
	held := make([]string, len(interruptibleWakeCalls))
	for round := range held {
		held[round] = heldWakeCall(round)
	}
	if !reflect.DeepEqual(held, interruptibleWakeCalls) {
		t.Fatalf("held calls = %v, want each of %v once", held, interruptibleWakeCalls)
	}
	if held[0] != "hosting.instance.create" {
		t.Fatalf("the smoke suite holds %s, want the create", held[0])
	}
}

func TestSummarizeDurationsUsesNearestRank(t *testing.T) {
	if got := summarizeDurations(nil); got != (durationSummary{}) {
		t.Fatalf("empty summary = %+v", got)
	}
	values := make([]float64, 20)
	for i := range values {
		values[i] = float64(20 - i)
	}
	if got := summarizeDurations(values); got != (durationSummary{Count: 20, P50: 10, P95: 19, Max: 20}) {
		t.Fatalf("summary of 1..20 = %+v", got)
	}
}

func reliabilityStep(id string, status protocolstate.StepStatus, started, completed int, input string) store.OperationStep {
	base := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	start, end := base.Add(time.Duration(started)*time.Second), base.Add(time.Duration(completed)*time.Second)
	return store.OperationStep{StepID: id, Status: status, StartedAt: &start, CompletedAt: &end, Input: json.RawMessage(input)}
}

func TestVerifiedRestoresBeforeStartFindsUnsafeOrders(t *testing.T) {
	ok := protocolstate.StepSucceeded
	restore := reliabilityStep(wakeRestoreStep, ok, 1, 2, `{}`)
	inspect := reliabilityStep(wakeInspectStep, ok, 3, 4, `{"backup_id":"backup-1"}`)
	start := reliabilityStep(wakeStartStep, ok, 5, 6, `{}`)
	cases := []struct {
		name  string
		steps []store.OperationStep
		want  string
	}{
		{"verified", []store.OperationStep{restore, inspect, start}, ""},
		{"never started", []store.OperationStep{restore}, ""},
		{"started before the inspection ended", []store.OperationStep{restore, reliabilityStep(wakeInspectStep, ok, 3, 6, `{"backup_id":"backup-1"}`), reliabilityStep(wakeStartStep, ok, 5, 7, `{}`)},
			"wake op started the game before a verified restore"},
		{"inspection failed", []store.OperationStep{restore, reliabilityStep(wakeInspectStep, protocolstate.StepFailed, 3, 4, `{}`), start},
			"wake op started the game before a verified restore"},
		{"no inspection", []store.OperationStep{restore, start}, "wake op started the game before a verified restore"},
		{"other backup", []store.OperationStep{restore, reliabilityStep(wakeInspectStep, ok, 3, 4, `{"backup_id":"backup-2"}`), start},
			`wake op inspected backup "backup-2", want "backup-1"`},
	}
	for _, tc := range cases {
		err := verifiedRestoresBeforeStart([]store.OperationRecord{{OperationID: "op", Steps: tc.steps}}, "backup-1")
		if got := errorText(err); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestOneCreatePerWakeCountsOnlyWakesThatCouldCreate(t *testing.T) {
	create := store.OperationRecord{Steps: []store.OperationStep{reliabilityStep(wakeCreateStep, protocolstate.StepSucceeded, 1, 2, `{}`)}}
	failedBefore := store.OperationRecord{Steps: []store.OperationStep{{StepID: wakeCreateStep, Status: protocolstate.StepPending}}}
	cases := []struct {
		name    string
		created int
		records []store.OperationRecord
		want    string
	}{
		{"one wake", 1, []store.OperationRecord{create}, ""},
		{"refused wake", 0, []store.OperationRecord{failedBefore}, ""},
		{"rejoin after a wake without a VM", 1, []store.OperationRecord{failedBefore, create}, ""},
		{"rejoin creates twice", 2, []store.OperationRecord{failedBefore, create}, "2 VM creates for 1 wakes that reached the create step"},
		{"no accepted wake", 1, nil, "1 VM creates for 0 wakes that reached the create step"},
	}
	for _, tc := range cases {
		if got := errorText(oneCreatePerWake(tc.created, tc.records)); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestReadyOnlyAfterReadinessFindsUnprovenReadiness(t *testing.T) {
	last := func(status protocolstate.OperationStatus, steps ...store.OperationStep) store.OperationRecord {
		return store.OperationRecord{OperationID: "op", OperationType: "server.start", Status: status, Steps: steps}
	}
	proven := reliabilityStep(wakeReadinessStep, protocolstate.StepSucceeded, 1, 2, `{}`)
	failed := reliabilityStep(wakeReadinessStep, protocolstate.StepFailed, 1, 2, `{}`)
	cases := []struct {
		name  string
		state protocolstate.ServerState
		last  store.OperationRecord
		want  string
	}{
		{"proven", protocolstate.ServerReady, last(protocolstate.OperationSucceeded, proven), ""},
		{"readiness failed", protocolstate.ServerReady, last(protocolstate.OperationSucceeded, failed), "server is ready by server.start op (succeeded) without proven readiness"},
		{"no readiness step", protocolstate.ServerReady, last(protocolstate.OperationSucceeded), "server is ready by server.start op (succeeded) without proven readiness"},
		{"operation not finished", protocolstate.ServerReady, last(protocolstate.OperationRunning, proven), "server is ready by server.start op (running) without proven readiness"},
		{"not ready", protocolstate.ServerDegraded, last(protocolstate.OperationFailed, failed), ""},
	}
	for _, tc := range cases {
		if got := errorText(readyOnlyAfterReadiness(tc.state, tc.last)); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
