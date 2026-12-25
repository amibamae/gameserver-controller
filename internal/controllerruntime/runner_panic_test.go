package controllerruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const runnerPanicCanary = "runner-panic-canary"

// requirePanicLogged requires a log line with message that gives a string
// panic's type and the frame it came from, but never its value.
func requirePanicLogged(t *testing.T, line runnerLogLine, message, frame string) {
	t.Helper()
	if line.message != message || line.fields["panic_type"] != "string" {
		t.Fatalf("log line = %+v, want %q with panic type string", line, message)
	}
	if !strings.Contains(fmt.Sprint(line.fields["stack"]), frame) {
		t.Fatalf("log line does not name the frame %q: %+v", frame, line)
	}
	if strings.Contains(fmt.Sprint(line.fields), runnerPanicCanary) {
		t.Fatal("the panic value reached the log")
	}
}

// TestRunnerWorkersSurvivePanickingRuns panics once in as many runs as there
// are workers. Every worker must stay available for other operations, and the
// panicked operations must be free for the next scan.
func TestRunnerWorkersSurvivePanickingRuns(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	recorder := &runnerLogRecorder{}
	healthy := make(chan string, 1)
	w := idleRunner(16, recorder)
	w.cancel = cancel
	w.run = func(_ context.Context, id string) {
		if strings.HasPrefix(id, "panics-") {
			panic(runnerPanicCanary)
		}
		healthy <- id
	}
	w.startWorkers(ctx)
	defer w.stop()
	for i := range runnerWorkers {
		w.submit(fmt.Sprintf("panics-%d", i))
	}
	awaitRunnerCondition(ctx, t, "every panicking run to be logged", func() bool {
		return len(recorder.snapshot()) == runnerWorkers
	})
	w.submit("healthy")
	select {
	case <-healthy:
	case <-ctx.Done():
		t.Fatal("no worker was left to run another operation")
	}
	awaitRunnerCondition(ctx, t, "panicked operations to be released", func() bool {
		return !w.isReserved("panics-0")
	})
	for _, line := range recorder.snapshot() {
		requirePanicLogged(t, line, "operation run panicked", "runner_panic_test.go")
		if !strings.HasPrefix(fmt.Sprint(line.fields["operation_id"]), "panics-") {
			t.Fatalf("log line names the wrong operation: %+v", line)
		}
	}
}

// TestRunnerStopsRunningAnOperationThatKeepsPanicking pins the bound on
// retries: scans run the operation until the limit and then leave it alone,
// while they still run other operations.
func TestRunnerStopsRunningAnOperationThatKeepsPanicking(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	recorder := &runnerLogRecorder{}
	var healthyRuns atomic.Int32
	w := idleRunner(16, recorder)
	w.cancel = cancel
	w.run = func(_ context.Context, id string) {
		if id == "panics" {
			panic(runnerPanicCanary)
		}
		healthyRuns.Add(1)
	}
	w.startWorkers(ctx)
	defer w.stop()
	w.startScan(ctx, func() ([]store.StoredOperation, error) {
		return []store.StoredOperation{runnerRecord("panics", protocolstate.OperationRunning), runnerRecord("healthy", protocolstate.OperationWaiting)}, nil
	})
	awaitRunnerCondition(ctx, t, "the panic limit", func() bool { return len(recorder.snapshot()) == runnerPanicLimit })
	seen := healthyRuns.Load()
	awaitRunnerCondition(ctx, t, "more scans to run the healthy operation", func() bool { return healthyRuns.Load() >= seen+5 })
	w.submit("panics")
	lines := recorder.snapshot()
	if len(lines) != runnerPanicLimit || !w.isReserved("panics") {
		t.Fatalf("%d panics logged, reserved %v; want %d and still reserved", len(lines), w.isReserved("panics"), runnerPanicLimit)
	}
	for i, line := range lines {
		want := fmt.Sprintf("%d %v", i+1, i+1 == runnerPanicLimit)
		if got := fmt.Sprint(line.fields["panic_count"], " ", line.fields["stopped_until_restart"]); got != want {
			t.Fatalf("log line %d = %q, want %q", i, got, want)
		}
	}
}

// panickingOnce panics on the first completion of "panics" and then works.
type panickingOnce struct {
	saturationDefinition
	panicked *atomic.Bool
}

func (d panickingOnce) ValidateCompletion(_ context.Context, operation store.OperationRecord) error {
	if operation.OperationID == "panics" && d.panicked.CompareAndSwap(false, true) {
		panic(runnerPanicCanary)
	}
	return nil
}

// TestFaultWorkflowPanicLeavesTheControllerRunning runs a real runtime: one
// operation panics once, another accepted afterwards succeeds in the same
// process, and the first one then succeeds without a restart.
func TestFaultWorkflowPanicLeavesTheControllerRunning(t *testing.T) {
	recorder := &runnerLogRecorder{}
	runtime := saturationRuntime(t, panickingOnce{panicked: new(atomic.Bool)})
	runtime.StartRunner(context.Background(), recorder.log)
	acceptAndSubmit(t, runtime, "panics")
	acceptAndSubmit(t, runtime, "healthy")
	for _, operationID := range []string{"healthy", "panics"} {
		if status, err := awaitStatus(runtime, operationID, protocolstate.OperationSucceeded, 15*time.Second); err != nil {
			t.Fatalf("operation %s is %q (%v), want succeeded", operationID, status, err)
		}
	}
	for _, line := range recorder.snapshot() {
		if line.message == "operation run panicked" {
			requirePanicLogged(t, line, "operation run panicked", "ValidateCompletion")
			return
		}
	}
	t.Fatalf("the panic was not logged: %+v", recorder.snapshot())
}

// panickingInspector is a read-only hosting adapter that panics when called.
type panickingInspector struct{ descriptor adapter.Descriptor }

func (a panickingInspector) Descriptor() adapter.Descriptor { return a.descriptor }

func (panickingInspector) Invoke(context.Context, adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	panic(runnerPanicCanary)
}

// TestStartRunnerLogsContainedAdapterPanics pins that a contained adapter
// panic still reaches the controller log.
func TestStartRunnerLogsContainedAdapterPanics(t *testing.T) {
	recorder := &runnerLogRecorder{}
	runtime := saturationRuntime(t, saturationDefinition{})
	version := runtime.Schemas.ProtocolVersion()
	schema := "urn:gameserver-controller:" + version + ":common:external-resource-ref"
	inspector := panickingInspector{adapter.Descriptor{
		AdapterID: "hosting.panics", Category: adapter.CategoryHosting, DisplayName: "panicking adapter", ImplementationVersion: "test-1",
		ProtocolVersions: []string{version}, ContractVersions: []string{"1"}, RequiredPermissions: []string{},
		Capabilities: []adapter.Capability{{Name: "hosting.instance.inspect", Version: "1", InputSchemaURI: schema, OutputSchemaURI: schema,
			RequiredPermissions: []string{}, Constraints: map[string]any{}}},
	}}
	if err := runtime.Registry.Register(inspector); err != nil {
		t.Fatal(err)
	}
	runtime.StartRunner(context.Background(), recorder.log)
	request := adapter.InvokeRequest{JSONRPC: "2.0", ID: "request-1", Method: "adapter.invoke", Params: adapter.InvokeParams{
		ProtocolVersion: version, Capability: "hosting.instance.inspect",
		RequestContext: adapter.RequestContext{RequestID: "request-1", CorrelationID: "correlation-1", OperationID: "operation-1", StepID: "step-1",
			ServerID: "server-1", EnvironmentID: "staging", Deadline: time.Now().Add(time.Minute)},
		Input: json.RawMessage(`{"adapter_id":"hosting.panics","environment_id":"staging","resource_kind":"instance","external_id":"instance-1"}`),
	}}
	if _, err := runtime.Registry.Invoke(context.Background(), "hosting.panics", request); err == nil || err.Error() != "adapter call panicked (string)" {
		t.Fatalf("invoke error = %v", err)
	}
	lines := recorder.snapshot()
	if len(lines) != 1 {
		t.Fatalf("log lines = %+v, want one adapter panic", lines)
	}
	requirePanicLogged(t, lines[0], "adapter call panicked", "panickingInspector")
	if fields := lines[0].fields; fields["adapter_id"] != "hosting.panics" || fields["capability"] != "hosting.instance.inspect" {
		t.Fatalf("log fields = %+v", fields)
	}
}
