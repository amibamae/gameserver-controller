package adapterprocess

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

const expiredCall = "the call was not sent to the adapter process: context canceled"

// A call that expires while an earlier one is still running must not cost the
// adapter its healthy child.
func TestCallThatExpiresInTheQueueIsNotSent(t *testing.T) {
	f := startRelaunchFixture(t, "ok")
	serving := f.process.current.Load()
	slow := make(chan error, 1)
	go func() { slow <- f.invoke(context.Background(), "slow") }()
	f.awaitCall(t, "slow")

	ctx, cancel := context.WithCancel(t.Context())
	invoked, checked := make(chan error, 1), make(chan error, 1)
	go func() {
		request := invokeRequest(f.registry.ProtocolVersion(), time.Now().Add(time.Minute))
		request.ID = "queued"
		_, err := f.process.Invoke(ctx, request)
		invoked <- err
	}()
	go func() {
		_, err := f.process.Health(ctx)
		checked <- err
	}()
	cancel()
	appendRelaunchLine(t, f.directory, "finish-slow", "now")
	if err := <-slow; err != nil {
		t.Fatalf("slow call = %v", err)
	}
	err := <-invoked
	assertExpiredCall(t, err)
	var invocation *adapter.InvocationError
	if !errors.As(err, &invocation) || invocation.MayHaveSideEffects {
		t.Fatalf("expired call = %#v, want an InvocationError without side effects", err)
	}
	assertExpiredCall(t, <-checked)

	if f.process.failures != 0 || !f.process.retryAt.IsZero() {
		t.Fatalf("expired calls started a backoff: %d failures, retry at %s", f.process.failures, f.process.retryAt)
	}
	if err := f.invoke(t.Context(), "after"); err != nil {
		t.Fatal(err)
	}
	if f.process.current.Load() != serving {
		t.Fatal("the healthy child was replaced")
	}
	f.assertCalls(t, "slow after")
	f.assertLaunches(t, 1)
}

func assertExpiredCall(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, context.Canceled) || err.Error() != expiredCall {
		t.Fatalf("expired call = %v, want %q", err, expiredCall)
	}
}

// The backoff clock is read after the call was admitted and before a child is
// launched, so a hook there ends the process or the call at that moment.
func TestNoChildIsLaunchedOnceTheCallOrProcessEnded(t *testing.T) {
	f := startRelaunchFixture(t, "ok")
	f.killChild(t)
	previous := f.process.current.Load()
	previous.markFailed(errors.New("killed by the test"))
	for range 10 { // which end awaitExit notices first is up to the scheduler
		f.process.lifetime, f.process.end = context.WithCancel(context.Background())
		f.process.now = func() time.Time { f.process.end(); return f.clock }
		assertRelaunchError(t, f.invoke(t.Context(), "closed"), closedCall)

		f.process.lifetime, f.process.end = context.WithCancel(context.Background())
		f.process.retryAt = time.Time{}
		ctx, cancel := context.WithCancel(t.Context())
		f.process.now = func() time.Time { cancel(); return f.clock }
		assertEndedBeforeLaunch(t, f.invoke(ctx, "expired"))
		f.process.retryAt = time.Time{}
	}
	if f.process.current.Load() != previous {
		t.Fatal("a child was launched for a call or process that had ended")
	}
	f.assertLaunches(t, 1)
}

func assertEndedBeforeLaunch(t *testing.T, err error) {
	t.Helper()
	want := "adapter process failed: relaunch failed: context canceled"
	const waiting = "adapter process failed: relaunch failed: the previous adapter process has not exited"
	if err != nil && err.Error() == waiting {
		want = waiting
	}
	assertRelaunchError(t, err, want)
}
