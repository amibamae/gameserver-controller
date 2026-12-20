package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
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
)

var (
	// errNotStarted marks a batch whose test process never ran.
	errNotStarted = errors.New("the trials did not start")
	errInUse      = errors.New("-dir is in use by another run, or by trials or scripted adapters that a stopped run left behind; wait until they end")
)

// environment replaces every harness setting of the caller, so a scenario
// filter left in the shell cannot narrow the run. Windows ignores the case
// of a setting's name.
func (r runner) environment(b batch, reportPath string) []string {
	var env []string
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(entry), settingPrefix) {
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
// test does, and keeps their output in the attempt's log. The process shares
// the directory's lock, so the directory stays in use while it runs, even if
// this runner is killed.
func trialProcess(binary string, timeout time.Duration, lock *os.File) func(context.Context, []string, string) error {
	return func(ctx context.Context, env []string, logPath string) (err error) {
		log, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
		if err != nil {
			return fmt.Errorf("%w: create the batch log: %w", errNotStarted, err)
		}
		defer func() { err = errors.Join(err, log.Close()) }()
		command := exec.CommandContext(ctx, binary, "-test.run=^TestLifecycleReliability$", "-test.count=1", "-test.v",
			"-test.timeout="+timeout.String())
		command.Dir, command.Env, command.Stdout, command.Stderr = filepath.FromSlash(trialsPackage), env, log, log
		shareLock(command, lock)
		if err := command.Start(); err != nil {
			return fmt.Errorf("%w: %w", errNotStarted, err)
		}
		return command.Wait()
	}
}

// buildClean runs build on a checkout without local changes and returns the
// commit it was built from and the binary's digest. A checkout that changed
// during the build is refused, because the commit would be a guess.
func buildClean(ctx context.Context, build func() (string, error)) (revision, digest string, err error) {
	revision, err = cleanRevision(ctx)
	if err != nil {
		return "", "", err
	}
	if digest, err = build(); err != nil {
		return "", "", err
	}
	after, err := cleanRevision(ctx)
	if err != nil {
		return "", "", fmt.Errorf("after the build: %w", err)
	}
	if after != revision {
		return "", "", fmt.Errorf("the checkout moved from %s to %s during the build; start again", revision, after)
	}
	return revision, digest, nil
}

// buildTrials builds the trials' test binary and returns its digest.
func buildTrials(ctx context.Context, binary string) (string, error) {
	output, err := exec.CommandContext(ctx, "go", "test", "-c", "-o", binary, trialsPackage).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("build the trials: %w\n%s", err, output)
	}
	data, err := os.ReadFile(binary)
	if err != nil {
		return "", fmt.Errorf("read the built trials: %w", err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

// cleanRevision is the commit the reports are labelled with. Local changes
// are refused, because the label could not reproduce them.
func cleanRevision(ctx context.Context) (string, error) {
	status, err := commandOutput(ctx, "git", "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return "", err
	}
	if status != "" {
		changes := strings.Split(status, "\n")
		return "", fmt.Errorf("the working tree has %d local changes, such as %q; commit or remove them first", len(changes), changes[0])
	}
	return commandOutput(ctx, "git", "rev-parse", "HEAD")
}

// outsideRepository refuses a report directory in the working tree, where
// its own files would be local changes when the run resumes.
func outsideRepository(ctx context.Context, dir string) error {
	root, err := commandOutput(ctx, "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	root, rootErr := filepath.EvalSymlinks(filepath.FromSlash(root))
	dir, absErr := filepath.Abs(dir) // first, so links above the current directory are resolved too
	dir, dirErr := filepath.EvalSymlinks(dir)
	if err := errors.Join(rootErr, absErr, dirErr); err != nil {
		return fmt.Errorf("resolve -dir: %w", err)
	}
	// Rel fails for another drive, which is outside too.
	if inside, err := filepath.Rel(root, dir); err == nil && filepath.IsLocal(inside) {
		return errors.New("-dir must be outside the repository")
	}
	return nil
}

func commandOutput(ctx context.Context, name string, args ...string) (string, error) {
	output, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", name, args[0], err)
	}
	return strings.TrimRight(string(output), "\r\n"), nil
}
