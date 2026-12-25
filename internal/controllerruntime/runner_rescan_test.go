package controllerruntime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

func runnerRecord(id string, status protocolstate.OperationStatus) store.StoredOperation {
	return store.StoredOperation{Record: store.OperationRecord{OperationID: id, Status: status}}
}

// runnerScanWorker holds the initial workers until the test fills the queue.
// It reports the rediscovered target separately from those initial workers.
func runnerScanWorker(started chan<- struct{}, gate <-chan struct{}, target chan<- struct{}) func(context.Context, string) {
	return func(ctx context.Context, id string) {
		switch {
		case id == "target":
			target <- struct{}{}
		case strings.HasPrefix(id, "worker-"):
			started <- struct{}{}
			select {
			case <-gate:
			case <-ctx.Done():
			}
		}
	}
}

func TestRunnerScanRediscoversDroppedHint(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	started := make(chan struct{}, runnerWorkers)
	gate := make(chan struct{})
	target := make(chan struct{}, 1)
	w := newRunner(ctx, cancel, runnerScanWorker(started, gate, target))
	defer w.stop()
	for i := range runnerWorkers {
		w.submit(fmt.Sprintf("worker-%d", i))
	}
	for range runnerWorkers {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("workers did not start")
		}
	}
	for i := range cap(w.queue) {
		w.submit(fmt.Sprintf("queued-%d", i))
	}
	w.submit("target")
	w.mu.Lock()
	reserved := w.queued["target"]
	w.mu.Unlock()
	if reserved {
		t.Fatal("expected full queue to drop only the scheduling hint")
	}
	done := make(chan error, 1)
	go func() {
		done <- w.scan(ctx, func() ([]store.StoredOperation, error) {
			return []store.StoredOperation{runnerRecord("target", protocolstate.OperationPending)}, nil
		})
	}()
	close(gate)
	select {
	case <-target:
	case <-ctx.Done():
		t.Fatal("durably pending operation was not rediscovered")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRunnerScanKeepsActiveOperationReserved(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	started := make(chan struct{}, 2)
	w := newRunner(ctx, cancel, func(ctx context.Context, _ string) {
		started <- struct{}{}
		<-ctx.Done()
	})
	defer w.stop()
	w.submit("active")
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("operation did not start")
	}
	w.submit("active")
	if err := w.scan(ctx, func() ([]store.StoredOperation, error) {
		return []store.StoredOperation{runnerRecord("active", protocolstate.OperationRunning)}, nil
	}); err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	reserved := w.queued["active"]
	queueLength := len(w.queue)
	w.mu.Unlock()
	if !reserved || queueLength != 0 {
		t.Fatal("active operation lost its reservation or was queued again")
	}
	select {
	case <-started:
		t.Fatal("operation dispatched twice")
	default:
	}
}

func TestRunnerScanSelectsOnlyAutomaticWork(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	w := &runner{queue: make(chan string, 8), queued: map[string]bool{}}
	records := []store.StoredOperation{
		runnerRecord("pending", protocolstate.OperationPending),
		runnerRecord("running", protocolstate.OperationRunning),
		runnerRecord("waiting", protocolstate.OperationWaiting),
		runnerRecord("reconciling", protocolstate.OperationReconciling),
		runnerRecord("operator", protocolstate.OperationNeedsOperator),
		runnerRecord("cancel", protocolstate.OperationCancellationRequested),
		runnerRecord("done", protocolstate.OperationSucceeded),
	}
	if err := w.scan(ctx, func() ([]store.StoredOperation, error) { return records, nil }); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"pending", "running", "waiting", "reconciling"} {
		select {
		case got := <-w.queue:
			if got != want {
				t.Fatalf("queued %q, want %q", got, want)
			}
		default:
			t.Fatalf("missing %q", want)
		}
	}
	if len(w.queue) != 0 {
		t.Fatal("operator, cancellation or terminal work was scheduled")
	}
}

// runnerLogLine is one call to the runner's log function.
type runnerLogLine struct {
	message string
	fields  map[string]any
}

// runnerLogRecorder records runner log calls from any goroutine.
type runnerLogRecorder struct {
	mu    sync.Mutex
	lines []runnerLogLine
}

func (r *runnerLogRecorder) log(message string, fields map[string]any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, runnerLogLine{message: message, fields: fields})
}

func (r *runnerLogRecorder) snapshot() []runnerLogLine {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]runnerLogLine(nil), r.lines...)
}

// idleRunner is a runner with no workers, so queued hints stay queued.
func idleRunner(capacity int, recorder *runnerLogRecorder) *runner {
	return &runner{queue: make(chan string, capacity), queued: map[string]bool{}, panics: map[string]int{}, interval: time.Millisecond, log: recorder.log}
}

func (w *runner) isReserved(operationID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.queued[operationID]
}

// awaitRunnerCondition polls condition until it holds or ctx ends.
func awaitRunnerCondition(ctx context.Context, t *testing.T, what string, condition func() bool) {
	t.Helper()
	for !condition() {
		select {
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s", what)
		case <-time.After(time.Millisecond):
		}
	}
}

func TestRunnerNewRunnerUsesProductionScanInterval(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	w := newRunner(ctx, cancel, func(context.Context, string) {})
	defer w.stop()
	if w.interval != 5*time.Second {
		t.Fatalf("scan interval = %v, want 5s", w.interval)
	}
}

func TestRunnerSubmitLogsOnlyHintsDroppedByFullQueue(t *testing.T) {
	recorder := &runnerLogRecorder{}
	w := idleRunner(1, recorder)
	w.submit("queued")
	w.submit("queued")
	if lines := recorder.snapshot(); len(lines) != 0 {
		t.Fatalf("a redundant hint was logged: %+v", lines)
	}
	w.submit("dropped")
	if w.isReserved("dropped") {
		t.Fatal("dropped hint kept its reservation")
	}
	lines := recorder.snapshot()
	if len(lines) != 1 || lines[0].message != "operation scheduling hint dropped" {
		t.Fatalf("log lines = %+v, want one dropped-hint line", lines)
	}
	if got := fmt.Sprint(lines[0].fields); got != "map[operation_id:dropped reason:runner queue full]" {
		t.Fatalf("dropped-hint fields = %s", got)
	}
}

func TestRunnerScanLoopLogsListFailureAndRescans(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	recorder := &runnerLogRecorder{}
	w := idleRunner(4, recorder)
	var mu sync.Mutex
	calls := 0
	w.startScan(ctx, func() ([]store.StoredOperation, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls == 1 {
			return nil, errors.New("store unavailable")
		}
		return []store.StoredOperation{runnerRecord("after-failure", protocolstate.OperationPending)}, nil
	})
	select {
	case got := <-w.queue:
		if got != "after-failure" {
			t.Fatalf("queued %q, want after-failure", got)
		}
	case <-ctx.Done():
		t.Fatal("the scan loop did not rescan after a list failure")
	}
	cancel()
	w.wg.Wait()
	lines := recorder.snapshot()
	if len(lines) != 1 || lines[0].message != "durable operation scan failed" {
		t.Fatalf("log lines = %+v, want one scan-failure line", lines)
	}
	if got := fmt.Sprint(lines[0].fields); got != "map[error:store unavailable]" {
		t.Fatalf("scan-failure fields = %s", got)
	}
}

func TestRunnerScanLoopShutdownReleasesBlockedReservationSilently(t *testing.T) {
	deadline, stopWaiting := context.WithTimeout(context.Background(), 10*time.Second)
	defer stopWaiting()
	ctx, cancel := context.WithCancel(deadline)
	recorder := &runnerLogRecorder{}
	w := idleRunner(1, recorder)
	w.queue <- "filler"
	w.startScan(ctx, func() ([]store.StoredOperation, error) {
		return []store.StoredOperation{runnerRecord("blocked", protocolstate.OperationPending)}, nil
	})
	awaitRunnerCondition(deadline, t, "the scan to reserve the blocked operation", func() bool { return w.isReserved("blocked") })
	cancel()
	stopped := make(chan struct{})
	go func() {
		w.wg.Wait()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-deadline.Done():
		t.Fatal("the scan loop did not stop while blocked on a full queue")
	}
	if w.isReserved("blocked") {
		t.Fatal("shutdown left the blocked operation reserved")
	}
	if lines := recorder.snapshot(); len(lines) != 0 {
		t.Fatalf("shutdown was logged as a scan failure: %+v", lines)
	}
}

func TestRunnerScanStopsBeforeReservingWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w := idleRunner(4, &runnerLogRecorder{})
	err := w.scan(ctx, func() ([]store.StoredOperation, error) {
		return []store.StoredOperation{runnerRecord("late", protocolstate.OperationPending)}, nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("scan error = %v, want context.Canceled", err)
	}
	if w.isReserved("late") || len(w.queue) != 0 {
		t.Fatal("a cancelled scan reserved or queued work")
	}
}

// TestRunnerDoesNotRequeueUnfinishedOperationBeforeNextScan pins that an
// operation whose run returns without progress (for example a persistent
// start error) is retried at most once per scan, never in a hot loop.
func TestRunnerDoesNotRequeueUnfinishedOperationBeforeNextScan(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var mu sync.Mutex
	runs := 0
	w := newRunner(ctx, cancel, func(context.Context, string) {
		mu.Lock()
		runs++
		mu.Unlock()
	})
	defer w.stop()
	w.interval = time.Hour
	w.startScan(ctx, func() ([]store.StoredOperation, error) {
		return []store.StoredOperation{runnerRecord("stuck", protocolstate.OperationPending)}, nil
	})
	runCount := func() int {
		mu.Lock()
		defer mu.Unlock()
		return runs
	}
	awaitRunnerCondition(ctx, t, "the first run", func() bool { return runCount() == 1 && !w.isReserved("stuck") })
	time.Sleep(50 * time.Millisecond)
	if got := runCount(); got != 1 || len(w.queue) != 0 {
		t.Fatalf("runs = %d, queue length = %d before the next scan, want 1 and 0", got, len(w.queue))
	}
}
