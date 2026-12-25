package adapterprocess

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

const (
	crashedCall = "adapter process failed: adapter output stopped: EOF"
	closedCall  = "adapter process failed: closed"
	changedCall = "adapter process failed: the relaunched adapter reported a different descriptor than the registered one; restart the controller to register it"
)

// assertHungLaunch checks the error of a relaunch that was ended while the
// child did not answer. On a slow machine the request may still be on its way.
func assertHungLaunch(t *testing.T, err error) {
	t.Helper()
	want := "adapter process failed: relaunch failed: adapter initialize failed: adapter process failed: deadline reached before the adapter responded"
	const sending = "adapter process failed: relaunch failed: adapter initialize failed: adapter process failed: deadline reached while sending to the adapter process"
	if err != nil && err.Error() == sending {
		want = sending
	}
	assertRelaunchError(t, err, want)
}

func TestCrashedAdapterIsRelaunchedByALaterCall(t *testing.T) {
	t.Setenv(relaunchLeakEnv, "controller-only")
	f := startRelaunchFixture(t, "crash,ok")
	err := f.invoke(t.Context(), "first")
	assertRelaunchError(t, err, crashedCall)
	var invocation *adapter.InvocationError
	if !errors.As(err, &invocation) || !invocation.MayHaveSideEffects {
		t.Fatalf("crashed call = %v, want an uncertain outcome", err)
	}
	f.assertLaunches(t, 1) // the failed call itself relaunches nothing
	for _, id := range []string{"second", "third"} {
		if err := f.invoke(t.Context(), id); err != nil {
			t.Fatalf("call after the crash = %v, want a relaunched adapter", err)
		}
	}
	f.assertCalls(t, "first second third")
	f.assertLaunches(t, 2)
}

func TestCrashLoopIsBoundedByBackoff(t *testing.T) {
	f := startRelaunchFixture(t, "crash")
	assertRelaunchError(t, f.invoke(t.Context(), "a"), crashedCall)
	assertRelaunchError(t, f.invoke(t.Context(), "b"), crashedCall)
	f.assertRefusedUntil(t, time.Second, "adapter process failed: relaunch is delayed after 2 consecutive failures; the call was not sent")
	assertRelaunchError(t, f.invoke(t.Context(), "c"), crashedCall)
	f.assertRefusedUntil(t, 2*time.Second, "adapter process failed: relaunch is delayed after 3 consecutive failures; the call was not sent")
	assertRelaunchError(t, f.invoke(t.Context(), "d"), crashedCall)
	f.assertCalls(t, "a b c d")
	f.assertLaunches(t, 4)
}

// assertRefusedUntil checks that calls are refused until exactly delay has
// passed, and leaves the clock there.
func (f *relaunchFixture) assertRefusedUntil(t *testing.T, delay time.Duration, want string) {
	t.Helper()
	launches := len(readRelaunchLines(t, f.directory, "launches"))
	assertRelaunchError(t, f.invoke(t.Context(), "refused"), want)
	f.clock = f.clock.Add(delay - time.Nanosecond)
	assertRelaunchError(t, f.invoke(t.Context(), "refused"), want)
	f.clock = f.clock.Add(time.Nanosecond)
	f.assertLaunches(t, launches)
}

func TestRelaunchDelayDoublesUpToTheCap(t *testing.T) {
	want := []time.Duration{0, 0, time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second,
		16 * time.Second, 32 * time.Second, time.Minute, time.Minute}
	for failures, delay := range want {
		if got := relaunchDelay(failures); got != delay {
			t.Errorf("delay after %d failures = %s, want %s", failures, got, delay)
		}
	}
	if got := relaunchDelay(1 << 40); got != time.Minute {
		t.Errorf("delay after many failures = %s, want the cap", got)
	}
}

func TestStableChildEndsTheBackoffSeries(t *testing.T) {
	f := startRelaunchFixture(t, "crash,crash,ok")
	assertRelaunchError(t, f.invoke(t.Context(), "a"), crashedCall)
	assertRelaunchError(t, f.invoke(t.Context(), "b"), crashedCall)
	f.clock = f.clock.Add(time.Second)
	if err := f.invoke(t.Context(), "c"); err != nil {
		t.Fatal(err)
	}

	f.clock = f.clock.Add(maxRelaunchDelay - time.Nanosecond)
	f.killChild(t)
	assertRelaunchError(t, f.invoke(t.Context(), "refused"),
		"adapter process failed: relaunch is delayed after 3 consecutive failures; the call was not sent")
	f.clock = f.clock.Add(2 * time.Second)
	if err := f.invoke(t.Context(), "d"); err != nil {
		t.Fatal(err)
	}

	f.clock = f.clock.Add(maxRelaunchDelay)
	f.killChild(t)
	if err := f.invoke(t.Context(), "e"); err != nil {
		t.Fatalf("call after a stable child died = %v, want an immediate relaunch", err)
	}
	f.assertCalls(t, "a b c d e")
}

func TestFailedLaunchesAreDelayedEvenAfterAStableChild(t *testing.T) {
	f := startRelaunchFixture(t, "ok,exit-at-start,ok")
	f.clock = f.clock.Add(time.Hour)
	f.killChild(t)
	err := f.invoke(t.Context(), "failed")
	if err == nil || !errors.Is(err, ErrProcessFailed) || !strings.HasPrefix(err.Error(), "adapter process failed: relaunch failed: adapter initialize failed: ") {
		t.Fatalf("call whose relaunch failed = %v", err)
	}
	if strings.Contains(err.Error(), stderrSecret) {
		t.Fatalf("error repeats the child's stderr: %v", err)
	}
	f.assertRefusedUntil(t, time.Second, "adapter process failed: relaunch is delayed after 2 consecutive failures; the call was not sent")
	if err := f.invoke(t.Context(), "second"); err != nil {
		t.Fatal(err)
	}
	f.assertCalls(t, "second")
	f.assertLaunches(t, 3)
}

func TestChildThatExitedBetweenCallsIsReplacedBeforeSending(t *testing.T) {
	f := startRelaunchFixture(t, "ok")
	f.killChild(t)
	if status, err := f.process.Health(t.Context()); err != nil || status != "healthy" {
		t.Fatalf("health after the child exited = %q, %v", status, err)
	}
	f.assertLaunches(t, 2)
	f.killChild(t)
	_, err := f.process.Health(t.Context())
	assertRelaunchError(t, err, "adapter process failed: relaunch is delayed after 2 consecutive failures; the call was not sent")
	f.assertLaunches(t, 2)
}

// brokenStdin fails every write, as the pipe of a dying child does.
type brokenStdin struct{}

func (brokenStdin) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
func (brokenStdin) Close() error              { return nil }

func TestFailedHealthCheckAllowsARelaunch(t *testing.T) {
	f := startRelaunchFixture(t, "ok")
	f.process.current.Load().stdin = brokenStdin{}
	_, err := f.process.Health(t.Context())
	assertRelaunchError(t, err, "adapter process failed: could not write to the adapter process")
	if f.process.failures != 1 {
		t.Fatalf("recorded %d failures, want 1", f.process.failures)
	}
	if err := f.invoke(t.Context(), "after"); err != nil {
		t.Fatal(err)
	}
	f.assertLaunches(t, 2)
}

func TestRelaunchedAdapterMustReportTheRegisteredDescriptor(t *testing.T) {
	for mode := range descriptorChanges {
		t.Run(mode, func(t *testing.T) {
			f := startRelaunchFixture(t, "ok,"+mode+",ok")
			f.killChild(t)
			assertRelaunchError(t, f.invoke(t.Context(), "first"), changedCall)
			awaitChildExit(t, f.process.current.Load())
			f.clock = f.clock.Add(time.Hour)
			assertRelaunchError(t, f.invoke(t.Context(), "second"), changedCall)
			f.assertCalls(t, "")
			f.assertLaunches(t, 2)
		})
	}
}

func TestCallsRefusedBeforeSendingReportNoSideEffects(t *testing.T) {
	f := startRelaunchFixture(t, "ok")
	if err := f.process.Close(); err != nil {
		t.Fatal(err)
	}
	_, err := f.process.Invoke(t.Context(), invokeRequest(f.registry.ProtocolVersion(), time.Now().Add(time.Minute)))
	var invocation *adapter.InvocationError
	if !errors.As(err, &invocation) || invocation.MayHaveSideEffects {
		t.Fatalf("refused call = %#v, want an InvocationError without side effects", err)
	}
}

func TestCloseIsFinalAfterAFailure(t *testing.T) {
	f := startRelaunchFixture(t, "crash,ok")
	assertRelaunchError(t, f.invoke(t.Context(), "first"), crashedCall)
	for range 2 {
		if err := f.process.Close(); err != nil {
			t.Fatal(err)
		}
	}
	f.clock = f.clock.Add(time.Hour)
	assertRelaunchError(t, f.invoke(t.Context(), "second"), closedCall)
	f.assertLaunches(t, 1)
}

func TestCloseInterruptsARelaunchInProgress(t *testing.T) {
	f := startRelaunchFixture(t, "crash,hang-at-start")
	f.process.config.StartTimeout = time.Hour
	assertRelaunchError(t, f.invoke(t.Context(), "first"), crashedCall)
	result := make(chan error, 1)
	go func() { result <- f.invoke(context.Background(), "second") }()
	f.awaitLaunches(t, 2)
	started := time.Now()
	if err := f.process.Close(); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > 30*time.Second {
		t.Fatalf("Close took %s, so it waited for the relaunch instead of ending it", elapsed)
	}
	select {
	case err := <-result:
		assertRelaunchError(t, err, closedCall)
	case <-time.After(15 * time.Second):
		t.Fatal("the call did not return after Close")
	}
	awaitChildExit(t, f.process.current.Load())
	f.assertCalls(t, "first")
}

func TestRelaunchHonorsTheCallersContext(t *testing.T) {
	f := startRelaunchFixture(t, "crash,hang-at-start,ok")
	f.process.config.StartTimeout = time.Hour
	assertRelaunchError(t, f.invoke(t.Context(), "first"), crashedCall)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	request := invokeRequest(f.registry.ProtocolVersion(), time.Now().Add(time.Minute))
	if _, err := f.process.Invoke(ctx, request); !errors.Is(err, context.Canceled) {
		t.Fatalf("call with an expired context = %v", err)
	}
	if f.process.failures != 1 {
		t.Fatalf("an expired call counted as a failed launch: %d failures", f.process.failures)
	}
	f.assertLaunches(t, 1)

	ctx, cancel = context.WithCancel(t.Context())
	result := make(chan error, 1)
	go func() { result <- f.invoke(ctx, "second") }()
	f.awaitLaunches(t, 2)
	cancel()
	assertHungLaunch(t, <-result)
	awaitChildExit(t, f.process.current.Load())
	f.clock = f.clock.Add(time.Second)
	if err := f.invoke(t.Context(), "third"); err != nil {
		t.Fatal(err)
	}
	f.assertCalls(t, "first third")
}

func TestRelaunchHonorsTheStartTimeout(t *testing.T) {
	f := startRelaunchFixture(t, "crash,hang-at-start")
	assertRelaunchError(t, f.invoke(t.Context(), "first"), crashedCall)
	awaitChildExit(t, f.process.current.Load())
	f.process.config.StartTimeout = 500 * time.Millisecond
	started := time.Now()
	assertHungLaunch(t, f.invoke(t.Context(), "second"))
	if elapsed := time.Since(started); elapsed > 30*time.Second {
		t.Fatalf("relaunch took %s, so only the call's own deadline ended it", elapsed)
	}
	awaitChildExit(t, f.process.current.Load())
}

func TestRelaunchedAdapterThatRefusesTheHandshakeIsStopped(t *testing.T) {
	f := startRelaunchFixture(t, "ok,refuse-protocol,ok")
	f.killChild(t)
	assertRelaunchError(t, f.invoke(t.Context(), "first"),
		"adapter process failed: relaunch failed: adapter initialize failed: adapter returned JSON-RPC error -32000: no mutually supported protocol version")
	awaitChildExit(t, f.process.current.Load())
	f.assertRefusedUntil(t, time.Second, "adapter process failed: relaunch is delayed after 2 consecutive failures; the call was not sent")
	if err := f.invoke(t.Context(), "second"); err != nil {
		t.Fatal(err)
	}
	f.assertCalls(t, "second")
}

func TestRelaunchWaitsForThePreviousChild(t *testing.T) {
	f := startRelaunchFixture(t, "ok")
	real := f.process.current.Load()
	f.process.current.Store(&child{exited: make(chan struct{}), failed: ErrProcessFailed})
	f.process.config.StartTimeout = time.Millisecond
	assertRelaunchError(t, f.invoke(t.Context(), "early"), "adapter process failed: relaunch failed: the previous adapter process has not exited")
	f.process.current.Store(real)
	f.assertLaunches(t, 1)
}

func TestRelaunchWithoutAnExecutableIsRetriedLater(t *testing.T) {
	f := startRelaunchFixture(t, "ok")
	path := f.process.config.Path
	f.process.config.Path = filepath.Join(f.directory, "missing.exe")
	f.killChild(t)
	err := f.invoke(t.Context(), "first")
	if err == nil || !strings.HasPrefix(err.Error(), "adapter process failed: relaunch failed: could not start adapter process: ") {
		t.Fatalf("call without an executable = %v", err)
	}
	f.process.config.Path = path
	f.clock = f.clock.Add(time.Second)
	if err := f.invoke(t.Context(), "second"); err != nil {
		t.Fatal(err)
	}
}

// A process the crashed child left behind must not keep its replacement from
// starting, although it holds the child's stdout and stderr open.
func TestRelaunchDoesNotWaitForOrphansOfTheChild(t *testing.T) {
	f := startRelaunchFixture(t, "orphan,ok")
	t.Cleanup(func() {
		if err := os.Remove(filepath.Join(f.directory, "hold")); err != nil {
			t.Error(err)
		}
	})
	f.killChild(t)
	if err := f.invoke(t.Context(), "first"); err != nil {
		t.Fatal(err)
	}
}

func TestStartKeepsItsOwnCopyOfTheArgumentsAndEnvironment(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args, env := []string{"-test.run=^TestHelperAdapterProcess$"}, []string{childModeEnv + "=ok"}
	process, err := Start(t.Context(), loadSchemas(t), Config{Path: executable, Args: args, Env: env,
		ControllerID: "test.controller", ControllerVersion: "0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	defer process.Close()
	args[0], env[0] = "-test.run=^$", "CHANGED=1"
	if process.config.Args[0] == args[0] || process.config.Env[0] == env[0] {
		t.Fatal("a caller can change how the adapter is relaunched")
	}
}

func TestNewStreamSessionRefusesTransfersOfTheEarlierOne(t *testing.T) {
	expiry := time.Now().Add(time.Minute)
	previous := &localStreamSession{used: map[string]time.Time{"old": expiry}}
	next := &localStreamSession{used: map[string]time.Time{"new": expiry}}
	next.refuseUsedBy(previous)
	if len(next.used) != 2 || !next.used["old"].Equal(expiry) || len(previous.used) != 1 {
		t.Fatalf("used transfers = %v, want both", next.used)
	}
	next.refuseUsedBy(nil)
	(*localStreamSession)(nil).refuseUsedBy(previous)
	if len(next.used) != 2 {
		t.Fatalf("used transfers = %v, want them unchanged", next.used)
	}
}

// Every launch goes through replaceCurrent, so this covers the call that hands
// the used IDs over on platforms without local streams too.
func TestReplacingTheChildKeepsUsedTransfersRefused(t *testing.T) {
	expiry := time.Now().Add(time.Minute)
	first := &child{streams: &localStreamSession{used: map[string]time.Time{"old": expiry}}}
	second := &child{streams: &localStreamSession{used: map[string]time.Time{}}}
	process := &Process{}
	for _, next := range []*child{first, second} {
		process.replaceCurrent(next)
		if process.current.Load() != next {
			t.Fatal("the new child is not the current one")
		}
	}
	if !second.streams.used["old"].Equal(expiry) {
		t.Fatalf("used transfers = %v, want the ID used by the first child", second.streams.used)
	}
}

func TestRelaunchRebuildsTheStreamSession(t *testing.T) {
	process, registry, root := startLocalProcessFixture(t, "exact")
	reference := fixtureStreamReference("a", streamFromAdapter)
	if err := invokeRelaunchedGet(t, registry, reference.TransferID); err != nil {
		t.Fatal(err)
	}
	before := streamSessionDirectory(t, root)
	current := process.current.Load()
	if err := current.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	awaitChildExit(t, current)
	assertEmptyStreamRoot(t, root)

	if err := invokeRelaunchedGet(t, registry, strings.Repeat("b", 64)); err != nil {
		t.Fatalf("stream after a relaunch = %v", err)
	}
	if after := streamSessionDirectory(t, root); after == before {
		t.Fatalf("relaunch reused the stream session %q", after)
	}
	if err := invokeRelaunchedGet(t, registry, reference.TransferID); err == nil {
		t.Fatal("a transfer ID of the previous session was accepted again")
	}
	if err := process.Close(); err != nil {
		t.Fatal(err)
	}
	assertEmptyStreamRoot(t, root)
}

func invokeRelaunchedGet(t *testing.T, registry *adapter.Registry, transferID string) error {
	t.Helper()
	reference := fixtureStreamReference("a", streamFromAdapter)
	reference.TransferID = transferID
	request := fixtureStreamRequest(t, registry.ProtocolVersion(), "get", reference)
	sink := &testStreamSink{}
	request.Params.RequestContext.SetStreamDestinations(map[string]io.WriteCloser{transferID: sink})
	if _, err := registry.Invoke(t.Context(), "storage.test", request); err != nil {
		return err
	}
	if sink.String() != streamTestBody {
		t.Fatalf("streamed %q, want %q", sink.String(), streamTestBody)
	}
	return nil
}

func streamSessionDirectory(t *testing.T, root string) string {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 1 {
		t.Fatalf("stream root has %d sessions (%v), want one", len(entries), err)
	}
	return entries[0].Name()
}
