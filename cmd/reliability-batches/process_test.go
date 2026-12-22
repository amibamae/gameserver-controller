package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// processMode makes TestLifecycleReliability below act as a trial process.
const (
	processMode = "RELIABILITY_BATCHES_TEST_PROCESS"
	// hangUntil names a file that ends the hang mode, and runnerLock the
	// lock that TestHelperRunner takes.
	hangUntil  = "RELIABILITY_BATCHES_TEST_RELEASE"
	runnerLock = "RELIABILITY_BATCHES_TEST_LOCK"
)

// TestLifecycleReliability has the name trialProcess runs, so this test
// binary can stand in for the trials' one. It does nothing in a normal run.
func TestLifecycleReliability(t *testing.T) {
	switch os.Getenv(processMode) {
	case "exit":
		directory, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		fmt.Println("verbose", testing.Verbose())
		fmt.Println("in", filepath.Base(directory), "timeout", flag.Lookup("test.timeout").Value, "seed", os.Getenv(settingPrefix+"SEED"))
	case "crash":
		os.Exit(2)
	case "hang":
		fmt.Println("hanging")
		for range 1200 {
			if _, err := os.Stat(os.Getenv(hangUntil)); err == nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
}

// startTrialProcess runs this test binary as the trials in mode.
func startTrialProcess(t *testing.T, ctx context.Context, mode, log string, lock *os.File) error {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	if err := os.MkdirAll(trialsPackage, 0o750); err != nil {
		t.Fatal(err)
	}
	return trialProcess(binary, 7*time.Minute, lock)(ctx, append(os.Environ(), processMode+"="+mode, settingPrefix+"SEED=9"), log)
}

func openLock(t *testing.T) (string, *os.File) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "lock")
	lock, err := lockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lock.Close(); err != nil {
			t.Error(err)
		}
	})
	return path, lock
}

func TestTrialProcessRunsTheTrials(t *testing.T) {
	_, lock := openLock(t)
	log := filepath.Join(t.TempDir(), "log")
	wantError(t, startTrialProcess(t, t.Context(), "exit", log, lock), "")
	data, err := os.ReadFile(log)
	if err != nil || !strings.Contains(string(data), "verbose true\nin controllerruntime timeout 7m0s seed 9\n") {
		t.Fatalf("log = %q, %v", data, err)
	}
}

func TestTrialProcessReportsACrash(t *testing.T) {
	_, lock := openLock(t)
	err := startTrialProcess(t, t.Context(), "crash", filepath.Join(t.TempDir(), "log"), lock)
	if !exitedItself(err, runtime.GOOS) {
		t.Fatalf("error = %v, want a crash", err)
	}
	// An interrupt that arrives as well does not excuse the crash.
	interruptedRun, interrupt := context.WithCancel(t.Context())
	interrupt()
	a := attempt{report: report{Planned: 10, NotAttempted: 10}}
	if got := a.howEnded(interruptedRun, err); got != "0 of 10 trials attempted, test process: exit status 2" {
		t.Fatalf("ending = %q, want the crash", got)
	}
}

func TestTrialProcessThatCannotRunDidNotStart(t *testing.T) {
	_, lock := openLock(t)
	err := trialProcess(filepath.Join(t.TempDir(), "missing"), time.Minute, lock)(t.Context(), nil, filepath.Join(t.TempDir(), "log"))
	if !errors.Is(err, errNotStarted) {
		t.Fatalf("error = %v, want %v", err, errNotStarted)
	}
}

// An interrupt must reach the process and end it.
func TestTrialProcessStopsOnAnInterrupt(t *testing.T) {
	_, lock := openLock(t)
	log := filepath.Join(t.TempDir(), "log")
	ctx, interrupt := context.WithCancel(t.Context())
	go func() {
		waitForText(ctx, log, "hanging")
		interrupt()
	}()
	started := time.Now()
	err := startTrialProcess(t, ctx, "hang", log, lock)
	if err == nil || time.Since(started) > 30*time.Second {
		t.Fatalf("interrupted process ended with %v after %s", err, time.Since(started))
	}
	if exitedItself(err, runtime.GOOS) {
		t.Fatalf("a killed process (%v) was taken for a crashed one", err)
	}
}

// TestHelperRunner is a runner process that the test below kills: it holds
// the lock named in its environment while trials hang.
func TestHelperRunner(t *testing.T) {
	path := os.Getenv(runnerLock)
	if path == "" {
		return
	}
	lock, err := lockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	err = trialProcess(os.Args[0], time.Minute, lock)(t.Context(), append(os.Environ(), processMode+"=hang"), path+".log")
	t.Fatalf("the test did not kill this runner: %v", err)
}

// Trials that outlive a killed runner keep the directory in use.
func TestLockIsHeldByTheTrialsOfAKilledRunner(t *testing.T) {
	directory := t.TempDir()
	path, release := filepath.Join(directory, "lock"), filepath.Join(directory, "release")
	if err := os.MkdirAll(filepath.Join(directory, trialsPackage), 0o750); err != nil {
		t.Fatal(err)
	}
	killed := startHelperRunner(t, directory, runnerLock+"="+path, hangUntil+"="+release)
	if !waitForText(t.Context(), path+".log", "hanging") {
		t.Error("the trials did not start")
	}
	if err := killed.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := killed.Wait(); err == nil {
		t.Fatal("the runner ended before it was killed")
	}
	if _, err := lockFile(path); !errors.Is(err, errInUse) {
		t.Fatalf("lock while the trials still run = %v, want %v", err, errInUse)
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	freed, err := lockWithin(path, 10*time.Second)
	if err != nil {
		t.Fatalf("lock after the trials ended: %v", err)
	}
	if err := freed.Close(); err != nil {
		t.Fatal(err)
	}
}

// startHelperRunner starts TestHelperRunner in directory with env added.
func startHelperRunner(t *testing.T, directory string, env ...string) *exec.Cmd {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	runner := exec.CommandContext(t.Context(), binary, "-test.run=^TestHelperRunner$")
	runner.Dir = directory
	runner.Env = append(os.Environ(), env...)
	if err := runner.Start(); err != nil {
		t.Fatal(err)
	}
	return runner
}

// lockWithin locks path, waiting up to limit while it is in use.
func lockWithin(path string, limit time.Duration) (*os.File, error) {
	deadline := time.Now().Add(limit)
	freed, err := lockFile(path)
	for errors.Is(err, errInUse) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		freed, err = lockFile(path)
	}
	return freed, err
}

// waitForText reports whether the file at path contained text in time.
func waitForText(ctx context.Context, path, text string) bool {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for ctx.Err() == nil {
		// The file may not exist yet; the deadline ends the wait.
		if data, _ := os.ReadFile(path); strings.Contains(string(data), text) {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func TestCleanRevisionSeesFilesThatGitIsToldToHide(t *testing.T) {
	enterRepository(t)
	git(t, "config", "status.showUntrackedFiles", "no")
	if err := os.WriteFile("new_test.go", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := cleanRevision(t.Context())
	wantError(t, err, `the working tree has 1 local changes, such as "?? new_test.go"; commit or remove them first`)
}

func TestOutsideRepositoryRefusesADirectoryInTheWorkingTree(t *testing.T) {
	enterRepository(t)
	if err := os.Mkdir("reports", 0o750); err != nil {
		t.Fatal(err)
	}
	wantError(t, outsideRepository(t.Context(), "reports"), "-dir must be outside the repository")
	wantError(t, outsideRepository(t.Context(), "."), "-dir must be outside the repository")
	wantError(t, outsideRepository(t.Context(), t.TempDir()), "")
}

func TestBuildCleanRefusesACheckoutThatChangesDuringTheBuild(t *testing.T) {
	enterRepository(t)
	before, err := cleanRevision(t.Context())
	wantError(t, err, "")
	revision, digest, err := buildClean(t.Context(), func() (string, error) { return "digest", nil })
	if err != nil || revision != before || digest != "digest" {
		t.Fatalf("clean build = %q, %q, %v", revision, digest, err)
	}
	_, _, err = buildClean(t.Context(), func() (string, error) { return "", errors.New("no compiler") })
	wantError(t, err, "no compiler")
	_, _, err = buildClean(t.Context(), func() (string, error) {
		writeSource(t, "new.go", "package x\n")
		commitAll(t)
		return "digest", nil
	})
	after, revisionErr := cleanRevision(t.Context())
	wantError(t, revisionErr, "")
	wantError(t, err, "the checkout moved from "+before+" to "+after+" during the build; start again")
	_, _, err = buildClean(t.Context(), func() (string, error) { return "digest", os.WriteFile("late.go", nil, 0o600) })
	wantError(t, err, `after the build: the working tree has 1 local changes, such as "?? late.go"; commit or remove them first`)
}

// tinyTrials is a trials package that writes the smallest valid report.
const tinyTrials = `package controllerruntime

import (
	"encoding/json"
	"os"
	"strconv"
	"testing"
)

func TestLifecycleReliability(t *testing.T) {
	number := func(name string) int {
		value, err := strconv.Atoi(os.Getenv("GSC_RELIABILITY_" + name))
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	trials := number("TRIALS")
	counts := map[string]int{"attempted": trials, "success": trials}
	data, err := json.Marshal(map[string]any{"kind": "gsc-lifecycle-reliability/v1", "revision": os.Getenv("GSC_RELIABILITY_REVISION"),
		"seed": number("SEED"), "first_trial": number("FIRST"), "planned": trials, "attempted": trials,
		"totals": counts, "scenarios": map[string]any{"wake": counts}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("GSC_RELIABILITY_REPORT"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}
`

// TestRunBuildsAndRunsTheTrialsOfACleanCheckout runs the whole command on a
// small repository: it passes, resumes as a pass, and refuses the same
// directory once the checkout is dirty, the source has changed or the
// directory is in use.
func TestRunBuildsAndRunsTheTrialsOfACleanCheckout(t *testing.T) {
	t.Setenv("GOFLAGS", "-trimpath")
	enterRepository(t)
	source := filepath.Join(trialsPackage, "trials_test.go")
	writeSource(t, "go.mod", "module example.invalid/tiny\n\ngo 1.24\n")
	writeSource(t, source, tinyTrials)
	commitAll(t)
	dir := t.TempDir()
	command := func() (int, string) {
		var stdout, stderr strings.Builder
		code := run(t.Context(), []string{"-trials", "3", "-batch", "2", "-dir", dir}, &stdout, &stderr)
		return code, stdout.String() + stderr.String()
	}
	for range 2 {
		code, output := command()
		if code != 0 || !strings.Contains(output, "planned 3, not attempted 0\n") ||
			!strings.Contains(output, "warning: built with GOFLAGS=-trimpath, so the commit alone may not reproduce this run\n") {
			t.Fatalf("exit code %d:\n%s", code, output)
		}
	}
	kept := dir
	dir = "reports"
	wantFailure(t, command, "-dir must be outside the repository")
	dir = kept
	// Same commit, another build.
	t.Setenv("GOFLAGS", "")
	wantFailure(t, command, "-dir holds a run with test binary ")
	t.Setenv("GOFLAGS", "-trimpath")
	lock, err := lockFile(filepath.Join(dir, "lock"))
	if err != nil {
		t.Fatal(err)
	}
	wantFailure(t, command, errInUse.Error())
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	writeSource(t, source, tinyTrials+"\nvar changed = 1\n")
	wantFailure(t, command, "the working tree has 1 local changes")
	commitAll(t)
	wantFailure(t, command, "-dir holds a run with commit ")
}

func wantFailure(t *testing.T, command func() (int, string), want string) {
	t.Helper()
	if code, output := command(); code != 1 || !strings.Contains(output, want) {
		t.Fatalf("exit code %d, want 1 and %q:\n%s", code, want, output)
	}
}

func writeSource(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func commitAll(t *testing.T) {
	t.Helper()
	git(t, "-c", "core.autocrlf=false", "add", "-A")
	git(t, "-c", "user.name=test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "change")
}

func TestTrialProcessNeverOverwritesALog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "batch.log")
	if err := os.WriteFile(path, []byte("earlier"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := trialProcess("unused", time.Minute, nil)(t.Context(), nil, path)
	if !errors.Is(err, os.ErrExist) || !errors.Is(err, errNotStarted) || !strings.HasPrefix(err.Error(), "the trials did not start: create the batch log: ") {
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
	if got := memoryUse([]int{5 * 1024, 2 * 1024, 4 * 1024}); got != ", up to 3 MB more host memory in use" {
		t.Fatalf("memory use = %q", got)
	}
}
