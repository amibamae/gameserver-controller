package controllerruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/adapterprocess"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const (
	referenceStopApplied  = "stop-applied.json"
	referenceStopCrashEnv = "GSC_REFERENCE_TEST_STOP_CONTROLLER"
	referenceStopRuntime  = "stop-runtime"
)

// Exercise recovery from a discarded graceful-stop reply after its effect.
func TestReferenceControllerRestartReconcilesGracefulStop(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	f := prepareReferenceFixture(t)
	before := f.open(t, false)
	cleanupReferenceController(t, before)
	before.StartRunner(ctx, nil)
	runReferenceOperation(t, ctx, before, "server.define", referenceDefinition())
	ready := assertReferenceReady(t, before, runReferenceOperation(t, ctx, before, "server.provision", referenceProvisionRequest()))
	if err := before.Close(); err != nil {
		t.Fatal(err)
	}

	executionConfig := f.processAdapterYAML(t, referenceExecution, "execution", false)
	pauseConfig := strings.Replace(executionConfig, "TestHelperReferenceAdapter", "TestHelperReferenceHoldStopAdapter", 1)
	interruptedConfig := strings.Replace(f.configText(t, false), executionConfig, pauseConfig, 1)
	f.load(t, interruptedConfig)
	operationID := interruptReferenceStop(t, ctx, f)
	inFlight := readReferenceInFlightStop(t, f.dir, operationID)

	after := f.openConfig(t, interruptedConfig)
	cleanupReferenceController(t, after)
	recovered := assertReferenceRecoveredStop(t, after, operationID)
	assertReferenceStopContract(t, inFlight, recovered)
	after.StartRunner(ctx, nil)
	completed := waitReferenceOperation(t, ctx, after, operationID)
	stopped := assertReferenceResult(t, after, completed, protocolstate.ServerStopped)
	if stopped.DataGenerationID != ready.DataGenerationID {
		t.Fatalf("stop recovery changed the data generation: %q -> %q", ready.DataGenerationID, stopped.DataGenerationID)
	}
	assertReferenceStopContract(t, recovered, completed)
	assertReferenceStepStatus(t, completed, referenceStopRuntime, protocolstate.StepSucceeded)
	assertReferenceStopReconciled(t, f.dir)
}

func interruptReferenceStop(t *testing.T, ctx context.Context, f referenceFixture) string {
	t.Helper()
	logPath := filepath.Join(f.dir, "interrupted-stop.log")
	log, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := log.Close(); err != nil {
			t.Error(err)
		}
	})
	child := exec.CommandContext(ctx, f.executable, "-test.run=^TestHelperReferenceCrashStopController$")
	child.Env = append(os.Environ(), referenceStopCrashEnv+"="+f.dir)
	child.Stdout, child.Stderr = log, log
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanupReferenceCrashProcess(t, child, f.dir) })

	id := waitReferenceMarker(t, ctx, f.dir, referenceOperationFile, logPath)
	waitReferenceMarker(t, ctx, f.dir, referenceStopApplied, logPath)
	if err := child.Process.Kill(); err != nil {
		t.Fatalf("kill controller with graceful-stop reply withheld: %v", err)
	}
	var exit *exec.ExitError
	if err := child.Wait(); !errors.As(err, &exit) {
		t.Fatalf("interrupted controller exit = %v, want abnormal exit", err)
	}
	waitReferenceMarker(t, ctx, f.dir, referenceProviderExit, logPath)
	return id
}

func readReferenceInFlightStop(t *testing.T, directory, operationID string) store.OperationRecord {
	t.Helper()
	durable, err := store.OpenBolt(filepath.Join(directory, "state", "controller.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := durable.Close(); err != nil {
			t.Error(err)
		}
	}()
	current, err := durable.GetOperation(operationID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Record.Status != protocolstate.OperationRunning {
		t.Fatalf("interrupted stop status = %q, want running", current.Record.Status)
	}
	step := assertReferenceStepStatus(t, current.Record, referenceStopRuntime, protocolstate.StepRunning)
	if step.Attempt != 1 || len(step.Output) != 0 {
		t.Fatalf("interrupted stop attempt = %d, output = %s, want one attempt and no reply", step.Attempt, step.Output)
	}
	assertReferenceLock(t, durable, operationID)
	return current.Record
}

func assertReferenceRecoveredStop(t *testing.T, controller *Runtime, operationID string) store.OperationRecord {
	t.Helper()
	recovered, err := controller.Store.GetOperation(operationID)
	if err != nil {
		t.Fatal(err)
	}
	if recovered.Record.Status != protocolstate.OperationReconciling {
		t.Fatalf("recovered stop status = %q, want reconciling", recovered.Record.Status)
	}
	step := assertReferenceStepStatus(t, recovered.Record, referenceStopRuntime, protocolstate.StepOutcomeUnknown)
	if step.Attempt != 1 || len(step.Output) != 0 {
		t.Fatalf("recovered stop attempt = %d, output = %s, want one attempt and no reply", step.Attempt, step.Output)
	}
	assertReferenceLock(t, controller.Store, operationID)
	return recovered.Record
}

func assertReferenceStopContract(t *testing.T, before, after store.OperationRecord) {
	t.Helper()
	previous := referenceStep(t, before, referenceStopRuntime)
	current := referenceStep(t, after, referenceStopRuntime)
	if current.Attempt != previous.Attempt || current.CapabilityVersion != previous.CapabilityVersion ||
		after.ProtocolVersion != before.ProtocolVersion {
		t.Fatalf("stop recovery changed the recorded attempt or contract: %#v -> %#v", previous, current)
	}
}

func assertReferenceStopReconciled(t *testing.T, directory string) {
	t.Helper()
	calls := assertReferenceCalls(t, directory, "execution", []string{
		"execution.unit.create", "execution.unit.start", "execution.unit.inspect",
		"execution.unit.inspect", "execution.unit.graceful_stop", "execution.unit.inspect",
	})
	var stop, inspect referenceDocument
	if err := errors.Join(json.Unmarshal(calls[4].Input, &stop), json.Unmarshal(calls[5].Input, &inspect)); err != nil {
		t.Fatal(err)
	}
	if stop["unit_ref"] == nil || !reflect.DeepEqual(stop["unit_ref"], inspect["unit_ref"]) {
		t.Fatalf("reconciliation inspected %v, want stopped unit %v", inspect["unit_ref"], stop["unit_ref"])
	}
	assertReferenceCalls(t, directory, "game", []string{"game.install", "game.readiness.check", "game.save.request"})
}

func TestHelperReferenceCrashStopController(t *testing.T) {
	dir := os.Getenv(referenceStopCrashEnv)
	if dir == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	controller := buildCrashReferenceController(t, dir)
	cleanupReferenceController(t, controller)
	controller.StartRunner(ctx, nil)
	accepted, replayed, err := acceptReferenceOperation(t, ctx, controller, "server.stop", referenceDocument{"drain": false})
	if err != nil || replayed {
		t.Fatalf("accept interrupted stop = replayed %v, %v", replayed, err)
	}
	if err := referenceWriteJSON(filepath.Join(dir, referenceOperationFile), accepted.Record.OperationID); err != nil {
		t.Fatal(err)
	}
	waitReferenceOperation(t, ctx, controller, accepted.Record.OperationID)
	t.Fatal("controller unexpectedly received the held stop reply")
}

type referenceHoldStopAdapter struct {
	*referenceProvider
	cancel context.CancelFunc
}

func (p referenceHoldStopAdapter) Invoke(ctx context.Context, request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	reply, err := p.referenceProvider.Invoke(ctx, request)
	if err != nil || request.Params.Capability != "execution.unit.graceful_stop" {
		return reply, err
	}
	if err := referenceWriteJSON(filepath.Join(p.directory, referenceStopApplied), "unit stopped"); err != nil {
		return adapter.InvokeResponse{}, err
	}
	// Serve handles one invocation at a time. The controller cannot send
	// another request on this transport until this reply is available.
	var next [1]byte
	if _, err := os.Stdin.Read(next[:]); !errors.Is(err, io.EOF) {
		return adapter.InvokeResponse{}, fmt.Errorf("expected transport EOF while holding stop reply, got %v", err)
	}
	p.cancel()
	return adapter.InvokeResponse{}, context.Canceled
}

func TestHelperReferenceHoldStopAdapter(t *testing.T) {
	if os.Getenv(referenceAdapterEnv) != referenceExecution {
		return
	}
	schemas, err := schemaregistry.Load()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := os.Getenv(referenceDirectoryEnv)
	provider := referenceHoldStopAdapter{
		referenceProvider: &referenceProvider{
			Scripted:  fakeadapter.New(referenceDescriptor(referenceExecution, schemas.ProtocolVersion())),
			directory: dir,
		},
		cancel: cancel,
	}
	output := referencePausedOutput{ctx: ctx, output: os.Stdout, directory: dir}
	err = adapterprocess.Serve(ctx, provider, os.Stdin, output, adapterprocess.ServeOptions{Schemas: schemas})
	if err != nil && ctx.Err() == nil {
		t.Fatal(err)
	}
	if err := referenceWriteJSON(filepath.Join(dir, referenceProviderExit), "execution stopped"); err != nil {
		t.Fatal(err)
	}
	os.Exit(0)
}
