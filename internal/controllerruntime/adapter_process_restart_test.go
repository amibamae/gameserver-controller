package controllerruntime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/adapterprocess"
	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
)

const (
	restartAdapterEnv    = "GSC_CONTROLLERRUNTIME_RESTART_ADAPTER"
	restartRelaunchIDEnv = "GSC_CONTROLLERRUNTIME_RESTART_RELAUNCH_ID"
	restartCapability    = "execution.fake.inspect"
	restartResource      = `{"adapter_id":"execution.local","environment_id":"staging","resource_kind":"unit","external_id":"unit-1"}`
)

// restartingAdapter crashes on the first call of its first launch. Later
// launches answer, under the adapter ID the test chose for them.
type restartingAdapter struct {
	id, version string
	crash       bool
}

func (a restartingAdapter) Descriptor() adapter.Descriptor {
	resource := "urn:gameserver-controller:" + a.version + ":common:external-resource-ref"
	return adapter.Descriptor{AdapterID: a.id, Category: adapter.CategoryExecution, DisplayName: "restarting adapter",
		ImplementationVersion: "test-1", ProtocolVersions: []string{a.version}, ContractVersions: []string{"1"}, RequiredPermissions: []string{},
		Capabilities: []adapter.Capability{{Name: restartCapability, Version: "1", InputSchemaURI: resource, OutputSchemaURI: resource, RequiredPermissions: []string{}}}}
}

func (a restartingAdapter) Invoke(_ context.Context, request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	if a.crash {
		os.Exit(3)
	}
	return adapter.InvokeResponse{JSONRPC: "2.0", ID: request.ID, Result: adapter.InvokeResult{Outcome: adapter.OutcomeCompleted,
		Output: json.RawMessage(restartResource), ObservedAt: time.Now().UTC()}}, nil
}

// TestHelperRestartingAdapter is not a real test: Build runs it as the process
// adapter. A marker file tells the first launch from later ones.
func TestHelperRestartingAdapter(t *testing.T) {
	marker := os.Getenv(restartAdapterEnv)
	if marker == "" {
		return
	}
	schemas, err := schemaregistry.Load()
	if err != nil {
		os.Exit(2)
	}
	implementation := restartingAdapter{id: os.Getenv(restartRelaunchIDEnv), version: schemas.ProtocolVersion()}
	if file, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600); err == nil {
		implementation.id, implementation.crash = "execution.local", true
		if err := file.Close(); err != nil {
			os.Exit(2)
		}
	}
	if err := adapterprocess.Serve(context.Background(), implementation, os.Stdin, os.Stdout, adapterprocess.ServeOptions{Schemas: schemas}); err != nil {
		os.Exit(2)
	}
	os.Exit(0)
}

func buildRestartRuntime(t *testing.T, relaunchID string) *Runtime {
	t.Helper()
	f := newFixture(t)
	marker := filepath.ToSlash(filepath.Join(f.dir, "launched"))
	text := strings.NewReplacer(
		"-test.run=^TestHelperRuntimeAdapter$", "-test.run=^TestHelperRestartingAdapter$",
		childAdapterEnv+"=execution.local", restartAdapterEnv+"="+marker+", "+restartRelaunchIDEnv+"="+relaunchID,
	).Replace(f.configText("execution.local"))
	runtime, err := f.build(t, f.load(t, text), f.credentials)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := runtime.Close(); err != nil {
			t.Error(err)
		}
	})
	return runtime
}

func inspectRestartAdapter(runtime *Runtime) error {
	_, err := runtime.Registry.Invoke(context.Background(), "execution.local", adapter.InvokeRequest{JSONRPC: "2.0", ID: "request-1", Method: "adapter.invoke",
		Params: adapter.InvokeParams{ProtocolVersion: runtime.Registry.ProtocolVersion(), Capability: restartCapability, Input: json.RawMessage(restartResource),
			RequestContext: adapter.RequestContext{RequestID: "request-1", CorrelationID: "correlation-1", OperationID: "operation-1",
				StepID: "step-1", EnvironmentID: "staging", Deadline: time.Now().Add(time.Minute)}}})
	return err
}

func assertRestartCrash(t *testing.T, runtime *Runtime) {
	t.Helper()
	const want = "adapter process failed: adapter output stopped: EOF"
	if err := inspectRestartAdapter(runtime); err == nil || err.Error() != want {
		t.Fatalf("call to the crashing adapter = %v, want %q", err, want)
	}
}

func TestRuntimeRecoversACrashedProcessAdapter(t *testing.T) {
	runtime := buildRestartRuntime(t, "execution.local")
	assertRestartCrash(t, runtime)
	if err := inspectRestartAdapter(runtime); err != nil {
		t.Fatalf("call after the crash = %v, want a relaunched adapter", err)
	}
	registry := runtime.Registry
	if err := runtime.Close(); err != nil {
		t.Fatal(err)
	}
	const want = "adapter process failed: closed"
	if err := inspectRestartAdapter(&Runtime{Registry: registry}); err == nil || err.Error() != want {
		t.Fatalf("call after Close = %v, want %q", err, want)
	}
}

func TestRuntimeRefusesARelaunchedAdapterWithAnotherIdentity(t *testing.T) {
	runtime := buildRestartRuntime(t, "execution.other")
	assertRestartCrash(t, runtime)
	const want = "adapter process failed: the relaunched adapter reported a different descriptor than the registered one; restart the controller to register it"
	for range 2 {
		err := inspectRestartAdapter(runtime)
		if err == nil || err.Error() != want || !errors.Is(err, adapterprocess.ErrProcessFailed) {
			t.Fatalf("call after another identity was reported = %v, want %q", err, want)
		}
	}
}
