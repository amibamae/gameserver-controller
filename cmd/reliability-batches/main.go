// Command reliability-batches runs many lifecycle reliability trials
// (TestLifecycleReliability) in batches on a Linux test host and adds up
// their reports. It is not part of CI. See docs/LIFECYCLE_RELIABILITY.md.
//
//	reliability-batches -trials 30000 -dir /var/tmp/gsc-reliability-30000
//
// Running the same command again resumes after an interruption: finished
// batches are kept and the interrupted one runs again from its start. Every
// report is kept. A batch whose test process ended early on its own fails
// the whole run for good, so a crash cannot be rerun into a pass. One
// directory holds one run, and only one runner can use it at a time.
//
// It exits 0 when every planned trial ran and none failed, 1 when the run
// failed or is unfinished, and 2 on a usage error.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), stopSignals()...)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

type options struct {
	Trials   int
	Batch    int
	Seed     uint64
	Workers  int
	Duration time.Duration
	Dir      string
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	opts, err := parseOptions(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, "reliability-batches:", err)
		return 2
	}
	if err := runBatches(ctx, opts, stdout); err != nil {
		fmt.Fprintln(stderr, "reliability-batches:", err)
		return 1
	}
	return 0
}

// runBatches builds the trials once, so every batch of this invocation runs
// the same binary.
func runBatches(ctx context.Context, opts options, stdout io.Writer) (err error) {
	if err := os.MkdirAll(opts.Dir, 0o750); err != nil {
		return fmt.Errorf("create the report directory: %w", err)
	}
	if err := outsideRepository(ctx, opts.Dir); err != nil {
		return err
	}
	lock, err := lockFile(filepath.Join(opts.Dir, "lock"))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	build, err := os.MkdirTemp("", "gsc-reliability-build-")
	if err != nil {
		return fmt.Errorf("create the build directory: %w", err)
	}
	// Best effort: a leftover build directory changes no result.
	defer func() { _ = os.RemoveAll(build) }()
	binary := filepath.Join(build, "trials.test")
	if runtime.GOOS == "windows" {
		binary += ".exe" // the controller refuses other names as adapter executables
	}
	revision, digest, err := buildClean(ctx, func() (string, error) { return buildTrials(ctx, binary) })
	if err != nil {
		return err
	}
	if err := warnOfBuildFlags(ctx, stdout); err != nil {
		return err
	}
	r := runner{options: opts, revision: revision, binary: digest, out: stdout,
		start: trialProcess(binary, opts.Duration+timeoutMargin, lock)}
	return r.run(ctx)
}

// stopSignals are the signals that interrupt the run. One that the caller
// ignores stays ignored, as SIGHUP is under nohup, so that a dropped SSH
// connection does not stop a run of many hours.
func stopSignals() []os.Signal {
	signals := []os.Signal{syscall.SIGTERM}
	for _, s := range []os.Signal{os.Interrupt, syscall.SIGHUP} {
		if !signal.Ignored(s) {
			signals = append(signals, s)
		}
	}
	return signals
}

// warnOfBuildFlags names a setting that can change the source or the build
// behind the commit, such as -overlay.
func warnOfBuildFlags(ctx context.Context, stdout io.Writer) error {
	flags, err := commandOutput(ctx, "go", "env", "GOFLAGS")
	if err == nil && flags != "" {
		fmt.Fprintf(stdout, "warning: built with GOFLAGS=%s, so the commit alone may not reproduce this run\n", flags)
	}
	return err
}

func parseOptions(args []string, stderr io.Writer) (options, error) {
	flags := flag.NewFlagSet("reliability-batches", flag.ContinueOnError)
	flags.SetOutput(stderr)
	opts := options{}
	flags.IntVar(&opts.Trials, "trials", 0, "total trials to run (required)")
	flags.IntVar(&opts.Batch, "batch", 1000, "trials in each batch")
	flags.Uint64Var(&opts.Seed, "seed", 1, "seed of the whole run")
	flags.IntVar(&opts.Workers, "workers", 2, "trials running at once, 1 to 16")
	flags.DurationVar(&opts.Duration, "batch-duration", 2*time.Hour, "longest time one batch may take; a batch that reaches it fails the run")
	flags.StringVar(&opts.Dir, "dir", "", "directory for the reports, outside the repository (required)")
	if err := flags.Parse(args); err != nil {
		return options{}, err
	}
	if err := opts.check(flags.NArg()); err != nil {
		return options{}, err
	}
	dir, err := filepath.Abs(opts.Dir)
	if err != nil {
		return options{}, fmt.Errorf("resolve -dir: %w", err)
	}
	opts.Dir = dir
	return opts, nil
}

func (o options) check(extra int) error {
	switch {
	case extra > 0:
		return fmt.Errorf("unexpected arguments after the flags: %d", extra)
	case o.Trials < 1 || o.Trials > 1_000_000:
		return fmt.Errorf("-trials must be from 1 to 1000000, got %d", o.Trials)
	case o.Batch < 1:
		return fmt.Errorf("-batch must be at least 1, got %d", o.Batch)
	case o.Workers < 1 || o.Workers > 16:
		return fmt.Errorf("-workers must be from 1 to 16, got %d", o.Workers)
	case o.Duration < time.Minute || o.Duration > 24*time.Hour:
		return fmt.Errorf("-batch-duration must be from 1m to 24h, got %s", o.Duration)
	case o.Dir == "":
		return errors.New("-dir is required")
	}
	return nil
}
