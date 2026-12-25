package controllerruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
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

// panickingCompletion panics while completing "panics" and completes the rest.
type panickingCompletion struct{ saturationDefinition }

func (d panickingCompletion) ValidateCompletion(_ context.Context, operation store.OperationRecord) error {
	if operation.OperationID == "panics" {
		panic(runnerPanicCanary)
	}
	return nil
}

// TestFaultWorkflowPanicHoldsOnlyItsOwnOperation runs a real runtime: one
// operation panics and is held, and an operation accepted afterwards succeeds
// in the same process.
func TestFaultWorkflowPanicHoldsOnlyItsOwnOperation(t *testing.T) {
	recorder := &runnerLogRecorder{}
	runtime := saturationRuntime(t, panickingCompletion{})
	runtime.StartRunner(context.Background(), recorder.log)
	acceptAndSubmit(t, runtime, "panics")
	if status, err := awaitStatus(runtime, "panics", protocolstate.OperationNeedsOperator, 10*time.Second); err != nil {
		t.Fatalf("panicking operation is %q (%v), want needs_operator", status, err)
	}
	acceptAndSubmit(t, runtime, "healthy")
	if status, err := awaitStatus(runtime, "healthy", protocolstate.OperationSucceeded, 10*time.Second); err != nil {
		t.Fatalf("later operation is %q (%v), want succeeded", status, err)
	}
	line := recorder.snapshot()[0]
	requirePanicLogged(t, line, "operation run finished", "ValidateCompletion")
	if line.fields["error"] != "workflow panicked (string)" {
		t.Fatalf("log line = %+v", line)
	}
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
