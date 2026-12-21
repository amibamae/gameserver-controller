package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// interruptGrace lets an interrupt that stopped the trials first also reach
// this process, so it is not taken for a crash.
const interruptGrace = time.Second

// How an attempt ended, as stored next to its report. Any other text is why
// the test process stopped early on its own, which fails the run for good.
// No file means that the runner died first, so nobody saw the ending.
const (
	endingSuffix   = ".ending"
	endUnknown     = ""
	endFinished    = "finished"
	endInterrupted = "interrupted"
)

// attempt is one start of a batch. Attempts never share a file.
type attempt struct {
	batch  batch
	number int
	report report
	ending string
	// crashed is whether the log shows a crash or a failed test.
	crashed bool
}

// finished reports whether the batch can count by this attempt: every trial
// ran, and the runner saw the test process end as the report explains.
func (a attempt) finished() bool {
	return a.ending == endFinished && a.report.complete()
}

func (a attempt) endedEarly() bool {
	return a.ending != endUnknown && a.ending != endFinished && a.ending != endInterrupted
}

// howEnded classifies a test process that the runner saw end. A failed trial
// fails the process too. A process that fails without one crashed, even if
// an interrupt arrived as well. An interrupt kills the process.
func (a attempt) howEnded(ctx context.Context, processErr error) string {
	failedTrials := a.report.failed() > 0
	if a.report.complete() && (processErr == nil || failedTrials) {
		return endFinished
	}
	crash := !failedTrials && (a.crashed || exitedItself(processErr, runtime.GOOS))
	if !crash && interrupted(ctx) {
		return endInterrupted
	}
	if a.report.Totals.Skipped > 0 {
		return fmt.Sprintf("%d trials skipped, because this platform cannot run the scripted adapters", a.report.Totals.Skipped)
	}
	return fmt.Sprintf("%d of %d trials attempted, test process: %v", a.report.Attempted, a.report.Planned, processErr)
}

// exitedItself reports whether a failed process ended on its own instead of
// being killed. A killed process has no exit code on Unix. On Windows it has
// code 1, like failed tests, so only the code 2 of a Go crash tells.
func exitedItself(err error, system string) bool {
	exit := new(exec.ExitError)
	if !errors.As(err, &exit) {
		return false
	}
	if system == "windows" {
		return exit.ExitCode() == 2
	}
	return exit.ExitCode() > 0
}

func interrupted(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return true
	case <-time.After(interruptGrace):
		return false
	}
}

// load returns the attempts of b recorded in the directory, in order.
func (r runner) load(b batch) ([]attempt, error) {
	var attempts []attempt
	for number := 1; ; number++ {
		path := r.path(b, number)
		found, err := anyExists(path+".log", path+".json", path+endingSuffix)
		if err != nil {
			return nil, err
		}
		if !found {
			return attempts, nil
		}
		a, err := r.loadAttempt(b, number)
		if err != nil {
			return nil, err
		}
		attempts = append(attempts, a)
	}
}

// loadAttempt reads one attempt. A missing report means no trial started.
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
	if a.crashed, err = logShowsCrash(path + ".log"); err != nil {
		return attempt{}, err
	}
	if a.ending, err = readEnding(path + endingSuffix); err != nil {
		return attempt{}, err
	}
	a.ending = a.settledEnding()
	return a, nil
}

// settledEnding is how the attempt ended, given its log and report: a crash
// that no failed trial explains, or a finished run without its full report,
// is a failure.
func (a attempt) settledEnding() string {
	switch {
	case a.ending == endUnknown && a.crashed && a.report.failed() == 0:
		return "its ending was not recorded, and its log shows a crash"
	case a.ending == endFinished && !a.report.complete():
		return "it finished, but its report is missing or incomplete"
	}
	return a.ending
}

func readEnding(path string) (string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return endUnknown, nil
	}
	if err != nil {
		return "", fmt.Errorf("read how an attempt ended: %w", err)
	}
	if ending := strings.TrimSpace(string(data)); ending != "" {
		return ending, nil
	}
	return "its ending file is empty", nil
}

// crashSign matches what Go prints when a test binary panics, times out, dies
// by a signal or fails. A panic message can follow other text on its line,
// but the goroutine dump after it starts a new one. Trial output is indented.
var crashSign = regexp.MustCompile(`(?m)^(panic: |fatal error: |SIG[A-Z]+: |goroutine \d+ .*\[.+\]:\r?$|--- FAIL: |FAIL(\t|\r?$))`)

// logShowsCrash looks for a crash in an attempt's log. The log of a healthy
// process that was killed shows none.
func logShowsCrash(path string) (bool, error) {
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("read an attempt's log: %w", err)
	}
	return crashSign.Match(data), nil
}

// syncFile makes a file that another process wrote survive a power loss.
func syncFile(path string) error {
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	return errors.Join(file.Sync(), file.Close())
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

// writeDurably writes a file that is either whole or missing, also after a
// full disk or a power loss.
func writeDurably(path string, data []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return errors.Join(err, os.Remove(file.Name()))
	}
	return os.Rename(file.Name(), path)
}
