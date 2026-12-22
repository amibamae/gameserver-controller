package main

import (
	"context"
	"errors"
	"fmt"
	"io"
)

// batch is one range of consecutive trial indexes.
type batch struct {
	First  int
	Trials int
}

// runner runs the batches of one directory. start runs one batch's trials
// and returns when they end. The files in the directory are the only record
// of the run: the summary is always read back from them.
type runner struct {
	options
	revision string
	// binary is the SHA-256 digest of the trials' test binary.
	binary string
	out    io.Writer
	start  func(ctx context.Context, env []string, logPath string) error
}

func plan(total, size int) []batch {
	var batches []batch
	for first := 0; first < total; first += size {
		batches = append(batches, batch{First: first, Trials: min(size, total-first)})
	}
	return batches
}

// run runs every batch that has no finished attempt yet, then prints the
// summary of all attempts. The caller holds the directory's lock.
func (r runner) run(ctx context.Context) error {
	if err := r.claim(); err != nil {
		return err
	}
	runErr := r.finishBatches(ctx)
	attempts, err := r.loadAll()
	if runErr == nil && err != nil {
		runErr = err
	}
	if err != nil {
		return runErr
	}
	problem := r.print(attempts).problem()
	if runErr == nil {
		runErr = endedEarly(attempts)
	}
	if runErr == nil {
		runErr = problem
	}
	return runErr
}

func (r runner) finishBatches(ctx context.Context) error {
	for _, b := range plan(r.Trials, r.Batch) {
		if err := r.finishBatch(ctx, b); err != nil {
			return err
		}
	}
	return nil
}

func (r runner) loadAll() ([]attempt, error) {
	var all []attempt
	for _, b := range plan(r.Trials, r.Batch) {
		attempts, err := r.load(b)
		if err != nil {
			return nil, err
		}
		all = append(all, attempts...)
	}
	return all, nil
}

// finishBatch adds an attempt of b if none has finished. An attempt that
// ended early on its own is an error, now and on every later run in this
// directory.
func (r runner) finishBatch(ctx context.Context, b batch) error {
	attempts, err := r.load(b)
	if err != nil {
		return err
	}
	if settled(attempts) {
		return endedEarly(attempts)
	}
	if ctx.Err() != nil {
		return errInterrupted
	}
	next, err := r.runAttempt(ctx, b, len(attempts)+1)
	if err != nil {
		return err
	}
	if next.ending == endInterrupted {
		return errInterrupted
	}
	return endedEarly([]attempt{next})
}

var errInterrupted = errors.New("interrupted: run the same command again to resume")

// settled reports whether a batch needs no further attempt.
func settled(attempts []attempt) bool {
	for _, a := range attempts {
		if a.endedEarly() || a.finished() {
			return true
		}
	}
	return false
}

func endedEarly(attempts []attempt) error {
	for _, a := range attempts {
		if a.endedEarly() {
			return fmt.Errorf("batch %d attempt %d ended early: %s; this run has failed, see its log and start a new run in another -dir",
				a.batch.First, a.number, a.ending)
		}
	}
	return nil
}

// runAttempt runs b once and records how it ended. The harness refuses an
// existing report file.
func (r runner) runAttempt(ctx context.Context, b batch, number int) (attempt, error) {
	path := r.path(b, number)
	fmt.Fprintf(r.out, "batch %d (%d trials), attempt %d\n", b.First, b.Trials, number)
	memory := watchMemory()
	processErr := r.start(ctx, r.environment(b, path+".json"), path+".log")
	used := memory()
	if errors.Is(processErr, errNotStarted) {
		return attempt{}, processErr
	}
	a, err := r.loadAttempt(b, number)
	if err != nil {
		return attempt{}, err
	}
	fmt.Fprintf(r.out, "  attempted %d of %d, failed %d, %.1f trials/min%s\n",
		a.report.Attempted, b.Trials, a.report.failed(), a.report.TrialsPerMin, used)
	a.ending = a.howEnded(ctx, processErr)
	if a.ending == endFinished {
		if err := syncFile(path + ".json"); err != nil {
			return attempt{}, fmt.Errorf("store the report of batch %d attempt %d: %w", b.First, number, err)
		}
	}
	if err := writeDurably(path+endingSuffix, []byte(a.ending+"\n")); err != nil {
		return attempt{}, fmt.Errorf("record that batch %d attempt %d ended (%s): %w", b.First, number, a.ending, err)
	}
	return a, nil
}
