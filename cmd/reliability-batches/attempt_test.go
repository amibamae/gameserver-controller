package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// killedRunner leaves batch 0 as a runner that was killed would: a report
// and a log, but no record of how the attempt ended.
func killedRunner(t *testing.T, r runner, left report, log string) string {
	t.Helper()
	wantError(t, r.claim(), "")
	path := r.path(batch{0, 10}, 1)
	writeReport(t, path+".json", left)
	if err := os.WriteFile(path+".log", []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The trials of a killed runner may go on and fail while the resumed run
// works. The summary must see what they reported last.
func TestRunCountsAFailureReportedWhileItResumed(t *testing.T) {
	fake := &fakeTrials{}
	r, out := newTestRunner(t, 10, fake)
	left := fakeReport(0, 10)
	stopAfter(&left, 4)
	path := killedRunner(t, r, left, "")
	fake.change = func(int, *report) error {
		stopAfter(&left, 6)
		failOne(&left)
		writeReport(t, path+".json", left)
		return nil
	}
	wantError(t, r.run(t.Context()), "1 trials failed, with 1 invariant violations")
	wantOutput(t, out, "extra attempt, not in the total: batch 0 attempt 1, ending unknown, attempted 6, failed 1, cut off while running 0 []\n")
}

// A complete report is no proof of a clean end, so the batch runs again.
func TestRunDoesNotCountAnAttemptWhoseEndingNobodySaw(t *testing.T) {
	fake := &fakeTrials{}
	r, out := newTestRunner(t, 10, fake)
	killedRunner(t, r, fakeReport(0, 10), "")
	wantError(t, r.run(t.Context()), "")
	wantStarts(t, fake, "0+10")
	wantOutput(t, out, "planned 10, not attempted 0\n",
		"extra attempt, not in the total: batch 0 attempt 1, ending unknown, attempted 10, failed 0, cut off while running 0 []\n")
}

func TestRunNamesTheTrialsAnInterruptCutOff(t *testing.T) {
	fake := &fakeTrials{}
	r, out := newTestRunner(t, 10, fake)
	left := fakeReport(0, 10)
	stopAfter(&left, 4)
	left.Unfinished = []int{4, 5}
	killedRunner(t, r, left, "")
	wantError(t, r.run(t.Context()), "")
	wantOutput(t, out, "attempted 4, failed 0, cut off while running 2 [4 5]\n")
}

func TestRunFailsForGoodOnAnUnrecordedCrash(t *testing.T) {
	const failed = "batch 0 attempt 1 ended early: %s; this run has failed, see its log and start a new run in another -dir"
	for name, log := range map[string]string{
		"panic": "panic: boom\n", "fatal error": "x\nfatal error: out of memory\n", "failed test": "--- FAIL: TestLifecycleReliability\n", "exit": "FAIL\n",
	} {
		t.Run(name, func(t *testing.T) {
			fake := &fakeTrials{}
			r, _ := newTestRunner(t, 10, fake)
			killedRunner(t, r, fakeReport(0, 10), log)
			wantError(t, r.run(t.Context()), fmt.Sprintf(failed, "its ending was not recorded, and its log shows a crash"))
			wantStarts(t, fake)
		})
	}
	t.Run("empty ending", func(t *testing.T) {
		fake := &fakeTrials{}
		r, _ := newTestRunner(t, 10, fake)
		path := killedRunner(t, r, fakeReport(0, 10), "")
		if err := os.WriteFile(path+endingSuffix, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		wantError(t, r.run(t.Context()), fmt.Sprintf(failed, "its ending file is empty"))
		wantStarts(t, fake)
	})
}

// An interrupt does not excuse a process whose log shows a crash.
func TestRunRecordsACrashDespiteAnInterrupt(t *testing.T) {
	ctx, interrupt := context.WithCancel(t.Context())
	fake := &fakeTrials{}
	r, _ := newTestRunner(t, 10, fake)
	start := r.start
	r.start = func(ctx context.Context, env []string, logPath string) error {
		defer interrupt()
		err := start(ctx, env, logPath)
		return errors.Join(err, os.WriteFile(logPath, []byte("panic: boom\n"), 0o600))
	}
	fake.change = func(_ int, r *report) error { stopAfter(r, 4); return errors.New("killed") }
	wantError(t, r.run(ctx), "batch 0 attempt 1 ended early: 4 of 10 trials attempted, test process: killed; this run has failed, see its log and start a new run in another -dir")
}

func TestRunDoesNotRecordAnEndingForTrialsThatDidNotStart(t *testing.T) {
	fake := &fakeTrials{}
	r, _ := newTestRunner(t, 10, fake)
	start := r.start
	r.start = func(context.Context, []string, string) error { return fmt.Errorf("%w: no memory", errNotStarted) }
	wantError(t, r.run(t.Context()), "the trials did not start: no memory")
	r.start = start
	wantError(t, r.run(t.Context()), "")
	wantStarts(t, fake, "0+10")
}

func TestRunStopsWhenItCannotRecordAnEnding(t *testing.T) {
	fake := &fakeTrials{}
	r, _ := newTestRunner(t, 10, fake)
	fake.change = func(int, *report) error { return os.MkdirAll(r.path(batch{0, 10}, 1)+endingSuffix, 0o750) }
	if err := r.run(t.Context()); err == nil || !strings.HasPrefix(err.Error(), "read how an attempt ended: ") {
		t.Fatalf("error = %v, want the unreadable ending", err)
	}
}

// Two finished attempts can exist if a directory was copied. The first one
// counts, so a later one cannot improve the result.
func TestSummaryCountsTheFirstFinishedAttempt(t *testing.T) {
	first, second := fakeReport(0, 10), fakeReport(0, 10)
	first.Totals = counts{Attempted: 10, SafeRefusal: 10}
	s := summarize(10, []attempt{{number: 1, report: first, ending: endFinished}, {number: 2, report: second, ending: endFinished}})
	if s.totals.SafeRefusal != 10 || s.extra.Success != 10 {
		t.Fatalf("total %+v, extra %+v; want the first attempt in the total", s.totals, s.extra)
	}
}

func TestSummaryFailsOnAViolationWithoutAFailedTrial(t *testing.T) {
	r := fakeReport(0, 10)
	r.Violations = map[string]int{"one_instance_per_wake": 1}
	wantError(t, summarize(10, []attempt{{number: 1, report: r, ending: endFinished}}).problem(), "0 trials failed, with 1 invariant violations")
}

func TestClaimRefusesTheDirectoryOfAnotherRun(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*runner)
		want   string
	}{
		{"trials", func(r *runner) { r.Trials = 10 }, "-trials 30, not 10"},
		{"batch", func(r *runner) { r.Batch = 5 }, "-batch 10, not 5"},
		{"seed", func(r *runner) { r.Seed = 8 }, "-seed 7, not 8"},
		{"commit", func(r *runner) { r.revision = "def" }, "commit abc, not def"},
		{"binary", func(r *runner) { r.binary = "other" }, "test binary digest, not other"},
	} {
		t.Run(test.name, func(t *testing.T) {
			r, _ := newTestRunner(t, 30, &fakeTrials{})
			wantError(t, r.claim(), "")
			r.Workers++ // only how fast the run is, so it may change
			wantError(t, r.claim(), "")
			test.change(&r)
			wantError(t, r.run(t.Context()), "-dir holds a run with "+test.want+"; use the same one or another -dir")
		})
	}
}

func TestClaimRefusesADirectoryItCannotIdentify(t *testing.T) {
	r, _ := newTestRunner(t, 10, &fakeTrials{})
	writeReport(t, r.path(batch{0, 10}, 1)+".json", fakeReport(0, 10))
	wantError(t, r.claim(), "-dir holds 1 batch files but no run.json; use another -dir")
	path := filepath.Join(r.Dir, identityFile)
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantError(t, r.claim(), "read the run's identity "+path+": unexpected end of JSON input")
}

func TestReadReportRefusesCountsThatDoNotAddUp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "report.json")
	for _, test := range []struct {
		name   string
		change func(*report)
		want   string
	}{
		{"lost outcomes", func(r *report) { r.Scenarios["wake"] = counts{Attempted: 10, Success: 5} },
			"the outcomes of scenario wake do not add up to its 10 attempted trials"},
		{"negative", func(r *report) { r.Scenarios["wake"] = counts{Attempted: 10, Success: 11, Failed: -1} },
			"the outcomes of scenario wake do not add up to its 10 attempted trials"},
		{"missing trials", func(r *report) { r.Planned = 12 }, "10 attempted and not attempted trials, want 12"},
		{"too many trials", func(r *report) { r.Planned, r.NotAttempted = 8, -2 }, "-2 not attempted trials below zero, want 0"},
		{"other total", func(r *report) { r.Totals.Attempted = 9 }, "9 attempted trials in the totals, want 10"},
		{"hidden failure", func(r *report) { r.FailuresTotal = 1 }, "1 failures, want 0"},
		{"other scenarios", func(r *report) { r.Scenarios = nil },
			"the scenarios add up to {Attempted:0 Success:0 SafeRefusal:0 Failed:0 Skipped:0 TimedOut:0 Retries:0}, not to the totals {Attempted:10 Success:10 SafeRefusal:0 Failed:0 Skipped:0 TimedOut:0 Retries:0}"},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := fakeReport(0, 10)
			test.change(&r)
			writeReport(t, path, r)
			_, err := readReport(path)
			wantError(t, err, "batch report "+path+" contradicts itself: "+test.want)
		})
	}
}
