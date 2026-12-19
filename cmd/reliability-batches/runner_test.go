package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeTrials stands in for the trial process: it writes the report the
// harness would write for the batch named by its environment.
type fakeTrials struct {
	t      *testing.T
	starts []string
	// change edits the report of the batch that starts at first, and returns
	// the error of the test process.
	change func(first int, r *report) error
}

func (f *fakeTrials) start(_ context.Context, env []string, logPath string) error {
	first, trials := f.number(env, "FIRST"), f.number(env, "TRIALS")
	f.starts = append(f.starts, fmt.Sprintf("%d+%d", first, trials))
	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		return err
	}
	r := fakeReport(first, trials)
	r.Revision = lastSetting(env, "REVISION")
	var processErr error
	if f.change != nil {
		processErr = f.change(first, &r)
	}
	if r.Kind != "" {
		writeReport(f.t, lastSetting(env, "REPORT"), r)
	}
	return processErr
}

func (f *fakeTrials) number(env []string, name string) int {
	value, err := strconv.Atoi(lastSetting(env, name))
	if err != nil {
		f.t.Errorf("setting %s: %v", name, err)
	}
	return value
}

func lastSetting(env []string, name string) string {
	var found string
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, settingPrefix+name+"="); ok {
			found = value
		}
	}
	return found
}

// fakeReport is a batch in which every trial succeeded.
func fakeReport(first, trials int) report {
	all := counts{Attempted: trials, Success: trials}
	return report{Kind: reportKind, Revision: "abc", Seed: 7, FirstTrial: first, Planned: trials, Attempted: trials,
		Totals: all, Scenarios: map[string]counts{"wake": all}}
}

// stopAfter makes r the report of a run that ended after attempted trials.
func stopAfter(r *report, attempted int) {
	r.Attempted, r.NotAttempted = attempted, r.Planned-attempted
	r.Totals = counts{Attempted: attempted, Success: attempted}
	r.Scenarios = map[string]counts{"wake": r.Totals}
}

func failOne(r *report) {
	r.Totals.Success--
	r.Totals.Failed++
	r.Scenarios = map[string]counts{"wake": r.Totals}
	r.Violations = map[string]int{"one_instance_per_wake": 1}
	r.Failures = []failure{{Trial: r.FirstTrial, Scenario: "wake", Repro: "repro command"}}
}

func writeReport(t *testing.T, path string, r report) {
	t.Helper()
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func newTestRunner(t *testing.T, trials int, fake *fakeTrials) (runner, *strings.Builder) {
	t.Helper()
	fake.t = t
	var out strings.Builder
	return runner{options: options{Trials: trials, Batch: 10, Seed: 7, Workers: 3, Duration: time.Hour, Dir: t.TempDir()},
		revision: "abc", out: &out, start: fake.start}, &out
}

func wantError(t *testing.T, err error, want string) {
	t.Helper()
	got := ""
	if err != nil {
		got = err.Error()
	}
	if got != want {
		t.Fatalf("error = %q, want %q", got, want)
	}
}

func wantStarts(t *testing.T, fake *fakeTrials, want ...string) {
	t.Helper()
	if !slices.Equal(fake.starts, want) {
		t.Fatalf("started batches %v, want %v", fake.starts, want)
	}
}

func wantOutput(t *testing.T, out *strings.Builder, lines ...string) {
	t.Helper()
	for _, line := range lines {
		if !strings.Contains(out.String(), line) {
			t.Fatalf("output has no %q:\n%s", line, out)
		}
	}
}

func TestRunCoversEveryTrialOnceAndDoesNotRepeatFinishedBatches(t *testing.T) {
	fake := &fakeTrials{}
	r, out := newTestRunner(t, 25, fake)
	wantError(t, r.run(t.Context()), "")
	wantStarts(t, fake, "0+10", "10+10", "20+5")
	wantOutput(t, out, "TOTAL                                     25        25            0       0        0         0        0\nplanned 25, not attempted 0\n")

	wantError(t, r.run(t.Context()), "")
	wantStarts(t, fake, "0+10", "10+10", "20+5")
}

func TestRunResumesAnInterruptedBatchAndKeepsItsAttempt(t *testing.T) {
	ctx, interrupt := context.WithCancel(t.Context())
	fake := &fakeTrials{change: func(first int, r *report) error {
		if first != 10 {
			return nil
		}
		stopAfter(r, 4)
		interrupt()
		return errors.New("signal: killed")
	}}
	r, out := newTestRunner(t, 30, fake)
	wantError(t, r.run(ctx), "interrupted: run the same command again to resume")
	wantError(t, r.run(ctx), "interrupted: run the same command again to resume")
	wantStarts(t, fake, "0+10", "10+10")
	wantOutput(t, out, "planned 30, not attempted 16\n")

	fake.change = nil
	out.Reset()
	wantError(t, r.run(t.Context()), "")
	wantStarts(t, fake, "0+10", "10+10", "10+10", "20+10")
	wantOutput(t, out, "planned 30, not attempted 0\n", "extra attempt, not in the total: batch 10 attempt 1, attempted 4, failed 0\n")
}

func TestRunStillFailsWhenTheInterruptedAttemptHadAFailure(t *testing.T) {
	ctx, interrupt := context.WithCancel(t.Context())
	fake := &fakeTrials{change: func(_ int, r *report) error {
		stopAfter(r, 4)
		failOne(r)
		interrupt()
		return errors.New("signal: killed")
	}}
	r, out := newTestRunner(t, 10, fake)
	wantError(t, r.run(ctx), "interrupted: run the same command again to resume")
	fake.change = nil
	wantError(t, r.run(t.Context()), "1 trials failed, with 1 invariant violations")
	wantOutput(t, out, "extra attempt, not in the total: batch 0 attempt 1, attempted 4, failed 1\n",
		"invariant violated: one_instance_per_wake x1\n", "failed trial 0 (wake): repro command\n")
}

func TestRunResumesWhenTheRunnerDiedBeforeTheFirstReport(t *testing.T) {
	for name, write := range map[string]func(path string) error{
		"log only":     func(path string) error { return os.WriteFile(path+".log", nil, 0o600) },
		"empty report": func(path string) error { return os.WriteFile(path+".json", nil, 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			fake := &fakeTrials{}
			r, out := newTestRunner(t, 10, fake)
			if err := write(r.path(batch{0, 10}, 1)); err != nil {
				t.Fatal(err)
			}
			wantError(t, r.run(t.Context()), "")
			wantOutput(t, out, "batch 0 (10 trials), attempt 2\n", "extra attempt, not in the total: batch 0 attempt 1, attempted 0, failed 0\n")
		})
	}
}

func TestRunContinuesAfterAFailedTrialAndNeverRerunsIt(t *testing.T) {
	fake := &fakeTrials{change: func(first int, r *report) error {
		if first != 0 {
			return nil
		}
		failOne(r)
		return errors.New("exit status 1")
	}}
	r, out := newTestRunner(t, 20, fake)
	for range 2 {
		wantError(t, r.run(t.Context()), "1 trials failed, with 1 invariant violations")
		wantStarts(t, fake, "0+10", "10+10")
	}
	wantOutput(t, out, "failed trial 0 (wake): repro command\n")
}

func TestSummaryListsTwentyFailuresAndCountsTheRest(t *testing.T) {
	fake := &fakeTrials{change: func(_ int, r *report) error {
		r.Totals.Success, r.Totals.Failed = 0, 25
		for trial := range 25 {
			r.Failures = append(r.Failures, failure{Trial: trial, Scenario: "wake", Repro: "repro command"})
		}
		return errors.New("exit status 1")
	}}
	r, out := newTestRunner(t, 25, fake)
	r.Batch = 25
	wantError(t, r.run(t.Context()), "25 trials failed, with 0 invariant violations")
	if listed := strings.Count(out.String(), "failed trial "); listed != 20 {
		t.Fatalf("listed %d failures, want 20:\n%s", listed, out)
	}
	wantOutput(t, out, "5 more failed trials; see the batch reports\n")
}

// A crash, a time limit and a skip all end a batch without an interruption.
// None of them may be turned into a pass by running the command again.
func TestRunFailsForGoodWhenABatchEndsEarlyOnItsOwn(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(int, *report) error
		ended  string
	}{
		{"crash", func(_ int, r *report) error { stopAfter(r, 4); return errors.New("exit status 2") },
			"4 of 10 trials attempted, test process: exit status 2"},
		{"crash before the report", func(_ int, r *report) error { r.Kind = ""; return errors.New("exit status 2") },
			"0 of 10 trials attempted, test process: exit status 2"},
		{"crash after the last trial", func(int, *report) error { return errors.New("exit status 2") },
			"10 of 10 trials attempted, test process: exit status 2"},
		{"skipped", func(_ int, r *report) error { r.Totals = counts{Attempted: 10, Skipped: 10}; return nil },
			"10 trials skipped, because this platform cannot run the scripted adapters"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := &fakeTrials{change: test.change}
			r, _ := newTestRunner(t, 20, fake)
			want := "batch 0 attempt 1 ended early: " + test.ended + "; this run has failed, see its log and start a new run in another -dir"
			wantError(t, r.run(t.Context()), want)
			fake.change = nil
			wantError(t, r.run(t.Context()), want)
			wantStarts(t, fake, "0+10")
		})
	}
}

func TestRunRefusesReportsOfAnotherRun(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*report)
		want   string
	}{
		{"format", func(r *report) { r.Kind = "other/v1" }, `batch 0 has report format "other/v1", want "gsc-lifecycle-reliability/v1"`},
		{"revision", func(r *report) { r.Revision = "def" }, "batch 0 ran at revision def, not abc; check that revision out or use another -dir"},
		{"seed", func(r *report) { r.Seed = 8 }, "batch 0 ran with seed 8, not 7; use the same seed or another -dir"},
		{"size", func(r *report) { r.Planned = 5 }, "batch 0 holds 5 trials from 0, not 10 from 0; use the same -trials and -batch or another -dir"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := &fakeTrials{}
			r, _ := newTestRunner(t, 10, fake)
			other := fakeReport(0, 10)
			test.change(&other)
			writeReport(t, r.path(batch{0, 10}, 1)+".json", other)
			wantError(t, r.run(t.Context()), test.want)
			wantStarts(t, fake)
		})
	}
}

// The last guard: a summary that misses planned trials is never a pass.
func TestSummaryRefusesMissingTrials(t *testing.T) {
	wantError(t, summarize(20, []attempt{{batch: batch{0, 10}, number: 1, report: fakeReport(0, 10)}}).problem(),
		"the run is incomplete: 10 of 20 trials attempted")
}

func TestRunRefusesAnUnreadableReport(t *testing.T) {
	r, _ := newTestRunner(t, 10, &fakeTrials{})
	path := r.path(batch{0, 10}, 1) + ".json"
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantError(t, r.run(t.Context()), "read batch report "+path+": unexpected end of JSON input")
}

func TestEnvironmentReplacesEverySettingOfTheCaller(t *testing.T) {
	t.Setenv("GSC_RELIABILITY_SCENARIO", "wake")
	t.Setenv("GSC_RELIABILITY_TRIALS", "1")
	r, _ := newTestRunner(t, 10, &fakeTrials{})
	var got []string
	for _, entry := range r.environment(batch{20, 10}, "report.json") {
		if strings.HasPrefix(entry, settingPrefix) {
			got = append(got, strings.TrimPrefix(entry, settingPrefix))
		}
	}
	want := []string{"TRIALS=10", "FIRST=20", "SEED=7", "PARALLEL=3", "MAX_DURATION=1h0m0s", "REPORT=report.json", "REVISION=abc"}
	if !slices.Equal(got, want) {
		t.Fatalf("settings = %v, want %v", got, want)
	}
}

func TestTrialProcessNeverOverwritesALog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "batch.log")
	if err := os.WriteFile(path, []byte("earlier"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := trialProcess("unused", time.Minute)(t.Context(), nil, path)
	if !errors.Is(err, os.ErrExist) || !strings.HasPrefix(err.Error(), "create the batch log: ") {
		t.Fatalf("error = %v, want a refusal to create the existing log", err)
	}
}

// enterRepository changes into a new repository with one commit.
func enterRepository(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
	git(t, "init", "-q")
	git(t, "-c", "user.name=test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "first")
}

func TestCleanRevisionRefusesLocalChanges(t *testing.T) {
	enterRepository(t)
	revision, err := cleanRevision(t.Context())
	if err != nil || len(revision) < 40 {
		t.Fatalf("clean revision = %q, %v", revision, err)
	}
	if err := os.WriteFile("new.go", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = cleanRevision(t.Context())
	wantError(t, err, `the working tree has 1 local changes, such as "?? new.go"; commit or remove them first`)
}

func git(t *testing.T, args ...string) {
	t.Helper()
	if output, err := exec.CommandContext(t.Context(), "git", args...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
}

func TestParseOptionsChecksItsBounds(t *testing.T) {
	valid := []string{"-trials", "30", "-dir", "reports"}
	opts, err := parseOptions(valid, io.Discard)
	wantError(t, err, "")
	if want := (options{Trials: 30, Batch: 1000, Seed: 1, Workers: 2, Duration: 2 * time.Hour, Dir: opts.Dir}); opts != want || !filepath.IsAbs(opts.Dir) {
		t.Fatalf("defaults = %+v, want %+v with an absolute directory", opts, want)
	}
	for _, test := range []struct {
		args []string
		want string
	}{
		{[]string{"-dir", "reports"}, "-trials must be from 1 to 1000000, got 0"},
		{[]string{"-trials", "1000001", "-dir", "reports"}, "-trials must be from 1 to 1000000, got 1000001"},
		{[]string{"-trials", "1"}, "-dir is required"},
		{append(slices.Clone(valid), "-batch", "0"), "-batch must be at least 1, got 0"},
		{append(slices.Clone(valid), "-workers", "17"), "-workers must be from 1 to 16, got 17"},
		{append(slices.Clone(valid), "-batch-duration", "1s"), "-batch-duration must be from 1m to 24h, got 1s"},
		{append(slices.Clone(valid), "extra"), "unexpected arguments after the flags: 1"},
	} {
		_, err := parseOptions(test.args, io.Discard)
		wantError(t, err, test.want)
	}
}

func TestRunExitCodes(t *testing.T) {
	if code := run(t.Context(), []string{"-h"}, io.Discard, io.Discard); code != 0 {
		t.Fatalf("help exit code = %d, want 0", code)
	}
	var stderr strings.Builder
	if code := run(t.Context(), nil, io.Discard, &stderr); code != 2 || stderr.String() != "reliability-batches: -trials must be from 1 to 1000000, got 0\n" {
		t.Fatalf("usage exit code = %d, stderr %q", code, stderr.String())
	}
	enterRepository(t)
	stderr.Reset()
	// This repository has no trials to build.
	if code := run(t.Context(), []string{"-trials", "1", "-dir", t.TempDir()}, io.Discard, &stderr); code != 1 || !strings.HasPrefix(stderr.String(), "reliability-batches: build the trials: exit status 1\n") {
		t.Fatalf("failure exit code = %d, stderr %q", code, stderr.String())
	}
}

func TestAvailableMemory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "meminfo")
	for content, want := range map[string]int{"MemTotal: 10 kB\nMemAvailable:    7 kB\n": 7, "MemTotal: 10 kB\n": 0, "MemAvailable: x kB\n": 0} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, ok := availableMemory(path); got != want || ok != (want > 0) {
			t.Fatalf("%q: available = %d, %t, want %d", content, got, ok, want)
		}
	}
	if _, ok := availableMemory(path + ".missing"); ok {
		t.Fatal("a missing file reported memory")
	}
}
