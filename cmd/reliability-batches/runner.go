package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	trialsPackage = "./internal/controllerruntime"
	settingPrefix = "GSC_RELIABILITY_"
	// timeoutMargin is how much later than the batch duration go test's own
	// deadline is. The harness stops starting trials two minutes before it.
	timeoutMargin = 5 * time.Minute
	// interruptGrace lets an interrupt that stopped the trials first also
	// reach this process, so it is not taken for a crash.
	interruptGrace = time.Second
)

// batch is one range of consecutive trial indexes.
type batch struct {
	First  int
	Trials int
}

// attempt is one start of a batch. Attempts never share a file, so a test
// process that outlived its runner cannot overwrite a later attempt.
type attempt struct {
	batch  batch
	number int
	report report
	// ended is why the test process stopped early on its own, empty when it
	// finished the batch or was interrupted together with the runner.
	ended string
}

// runner runs the batches of one directory. start runs one batch's trials
// and returns when they end.
type runner struct {
	options
	revision string
	out      io.Writer
	start    func(ctx context.Context, env []string, logPath string) error
}

func plan(total, size int) []batch {
	var batches []batch
	for first := 0; first < total; first += size {
		batches = append(batches, batch{First: first, Trials: min(size, total-first)})
	}
	return batches
}

// run runs every batch that has no complete attempt yet, then prints the
// summary of all attempts.
func (r runner) run(ctx context.Context) error {
	var all []attempt
	for _, b := range plan(r.Trials, r.Batch) {
		attempts, err := r.batchAttempts(ctx, b)
		all = append(all, attempts...)
		if err != nil {
			r.print(all)
			return err
		}
	}
	return r.print(all).problem()
}

// batchAttempts returns the attempts of b, adding one if none is complete.
// An attempt that ended early on its own is an error, now and on every later
// run in this directory.
func (r runner) batchAttempts(ctx context.Context, b batch) ([]attempt, error) {
	attempts, err := r.load(b)
	if err != nil {
		return attempts, err
	}
	if settled(attempts) {
		return attempts, endedEarly(attempts)
	}
	if ctx.Err() != nil {
		return attempts, errInterrupted
	}
	next, err := r.runAttempt(ctx, b, len(attempts)+1)
	if err != nil {
		return attempts, err
	}
	attempts = append(attempts, next)
	if next.ended == "" && !next.report.complete() {
		return attempts, errInterrupted
	}
	return attempts, endedEarly(attempts)
}

var errInterrupted = errors.New("interrupted: run the same command again to resume")

// settled reports whether a batch needs no further attempt.
func settled(attempts []attempt) bool {
	for _, a := range attempts {
		if a.ended != "" || a.report.complete() {
			return true
		}
	}
	return false
}

func endedEarly(attempts []attempt) error {
	for _, a := range attempts {
		if a.ended != "" {
			return fmt.Errorf("batch %d attempt %d ended early: %s; this run has failed, see its log and start a new run in another -dir",
				a.batch.First, a.number, a.ended)
		}
	}
	return nil
}

// runAttempt runs b once. The harness refuses an existing report file.
func (r runner) runAttempt(ctx context.Context, b batch, number int) (attempt, error) {
	path := r.path(b, number)
	fmt.Fprintf(r.out, "batch %d (%d trials), attempt %d\n", b.First, b.Trials, number)
	memory := watchMemory()
	startErr := r.start(ctx, r.environment(b, path+".json"), path+".log")
	used := memory()
	a, err := r.loadAttempt(b, number)
	if err != nil {
		return attempt{}, err
	}
	fmt.Fprintf(r.out, "  attempted %d of %d, failed %d, %.1f trials/min%s\n",
		a.report.Attempted, b.Trials, a.report.Totals.Failed, a.report.TrialsPerMin, used)
	// A failed trial fails the process too. A process that fails without one
	// is a crash the report does not show.
	explained := startErr == nil || a.report.Totals.Failed > 0
	if a.report.complete() && explained || interrupted(ctx) {
		return a, nil
	}
	a.ended = endReason(a.report, startErr)
	if err := os.WriteFile(path+".ended", []byte(a.ended+"\n"), 0o600); err != nil {
		return attempt{}, fmt.Errorf("record that batch %d ended early (%s): %w", b.First, a.ended, err)
	}
	return a, nil
}

func interrupted(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return true
	case <-time.After(interruptGrace):
		return false
	}
}

func endReason(r report, err error) string {
	if r.Totals.Skipped > 0 {
		return fmt.Sprintf("%d trials skipped, because this platform cannot run the scripted adapters", r.Totals.Skipped)
	}
	return fmt.Sprintf("%d of %d trials attempted, test process: %v", r.Attempted, r.Planned, err)
}

// load returns the attempts of b recorded in the directory, in order.
func (r runner) load(b batch) ([]attempt, error) {
	var attempts []attempt
	for number := 1; ; number++ {
		path := r.path(b, number)
		found, err := anyExists(path+".log", path+".json", path+".ended")
		if err != nil {
			return attempts, err
		}
		if !found {
			return attempts, nil
		}
		a, err := r.loadAttempt(b, number)
		if err != nil {
			return attempts, err
		}
		attempts = append(attempts, a)
	}
}

// loadAttempt reads one attempt. A missing report means no trial ran.
func (r runner) loadAttempt(b batch, number int) (attempt, error) {
	a := attempt{batch: b, number: number, report: report{Planned: b.Trials, NotAttempted: b.Trials}}
	path := r.path(b, number)
	loaded, err := readReport(path + ".json")
	if err == nil {
		a.report, err = loaded, loaded.matches(r.revision, r.Seed, b)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return attempt{}, err
	}
	ended, err := os.ReadFile(path + ".ended")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return attempt{}, fmt.Errorf("read how batch %d ended: %w", b.First, err)
	}
	a.ended = strings.TrimSpace(string(ended))
	return a, nil
}

func anyExists(paths ...string) (bool, error) {
	for _, path := range paths {
		_, err := os.Stat(path)
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return false, fmt.Errorf("look for an earlier attempt: %w", err)
		}
	}
	return false, nil
}

func (r runner) path(b batch, number int) string {
	return filepath.Join(r.Dir, fmt.Sprintf("batch-%07d-attempt-%d", b.First, number))
}

// environment replaces every harness setting of the caller, so a scenario
// filter left in the shell cannot narrow the run.
func (r runner) environment(b batch, reportPath string) []string {
	var env []string
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, settingPrefix) {
			env = append(env, entry)
		}
	}
	return append(env,
		settingPrefix+"TRIALS="+strconv.Itoa(b.Trials),
		settingPrefix+"FIRST="+strconv.Itoa(b.First),
		settingPrefix+"SEED="+strconv.FormatUint(r.Seed, 10),
		settingPrefix+"PARALLEL="+strconv.Itoa(r.Workers),
		settingPrefix+"MAX_DURATION="+r.Duration.String(),
		settingPrefix+"REPORT="+reportPath,
		settingPrefix+"REVISION="+r.revision,
	)
}

// trialProcess starts the built trials in their package directory, as go
// test does, and keeps their output in the attempt's log.
func trialProcess(binary string, timeout time.Duration) func(context.Context, []string, string) error {
	return func(ctx context.Context, env []string, logPath string) (err error) {
		log, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
		if err != nil {
			return fmt.Errorf("create the batch log: %w", err)
		}
		defer func() { err = errors.Join(err, log.Close()) }()
		command := exec.CommandContext(ctx, binary, "-test.run=^TestLifecycleReliability$", "-test.count=1",
			"-test.timeout="+timeout.String())
		command.Dir, command.Env, command.Stdout, command.Stderr = filepath.FromSlash(trialsPackage), env, log, log
		return command.Run()
	}
}

func buildTrials(ctx context.Context, binary string) error {
	output, err := exec.CommandContext(ctx, "go", "test", "-c", "-o", binary, trialsPackage).CombinedOutput()
	if err != nil {
		return fmt.Errorf("build the trials: %w\n%s", err, output)
	}
	return nil
}

// cleanRevision is the commit the reports are labelled with. Local changes
// are refused, because the label could not reproduce them.
func cleanRevision(ctx context.Context) (string, error) {
	status, err := exec.CommandContext(ctx, "git", "status", "--porcelain").Output()
	if err != nil {
		return "", fmt.Errorf("read the git status: %w", err)
	}
	if changes := strings.Split(strings.TrimSuffix(string(status), "\n"), "\n"); changes[0] != "" {
		return "", fmt.Errorf("the working tree has %d local changes, such as %q; commit or remove them first", len(changes), changes[0])
	}
	revision, err := exec.CommandContext(ctx, "git", "rev-parse", "HEAD").Output()
	if err != nil {
		return "", fmt.Errorf("read the git revision: %w", err)
	}
	return strings.TrimSpace(string(revision)), nil
}
