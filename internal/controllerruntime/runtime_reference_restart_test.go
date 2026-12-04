package controllerruntime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const (
	referenceCrashHelperEnv = "GSC_REFERENCE_TEST_CRASH_CONTROLLER"
	referenceOperationFile  = "operation-id.json"
)

// TestReferenceControllerRestartReconcilesCreatedVM kills a controller
// process after the scripted provider created a VM but while its response
// is still withheld. The restarted controller uses the same bbolt store.
func TestReferenceControllerRestartReconcilesCreatedVM(t *testing.T) {
	fixture := prepareReferenceFixture(t)
	value := fixture.load(t, fixture.configText(t, true))
	if err := Validate(value); err != nil {
		t.Fatalf("validate interrupted controller configuration: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	operationID, providerKey := interruptReferenceController(t, ctx, fixture)
	assertReferenceInterruptedCreate(t, fixture.dir, operationID, providerKey)

	controller := fixture.open(t, false)
	t.Cleanup(func() {
		if err := controller.Close(); err != nil {
			t.Error(err)
		}
	})
	assertReferenceRecoveredCreate(t, controller, operationID)
	controller.StartRunner(ctx, nil)
	completed := waitReferenceOperation(t, ctx, controller, operationID)
	assertReferenceReady(t, controller, completed)
	assertReferenceCreateReconciled(t, controller, fixture.dir, completed, providerKey)
}

func interruptReferenceController(t *testing.T, ctx context.Context, f referenceFixture) (string, string) {
	t.Helper()
	child, logPath := startReferenceCrashProcess(t, ctx, f)
	operationID := waitReferenceMarker(t, ctx, f.dir, referenceOperationFile, logPath)
	providerKey := waitReferenceMarker(t, ctx, f.dir, referenceVMLedger, logPath)
	if err := child.Process.Kill(); err != nil {
		t.Fatalf("terminate interrupted controller: %v", err)
	}
	var exit *exec.ExitError
	err := child.Wait()
	if !errors.As(err, &exit) || child.ProcessState.Success() {
		t.Fatalf("controller did not exit abnormally after it was killed: %v", err)
	}
	if err := releaseReferenceProvider(f.dir); err != nil {
		t.Fatalf("release interrupted provider: %v", err)
	}
	waitReferenceMarker(t, ctx, f.dir, referenceProviderExit, logPath)
	return operationID, providerKey
}

func startReferenceCrashProcess(t *testing.T, ctx context.Context, f referenceFixture) (*exec.Cmd, string) {
	t.Helper()
	logPath := filepath.Join(f.dir, "interrupted-controller.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := logFile.Close(); err != nil {
			t.Error(err)
		}
	})
	child := exec.CommandContext(ctx, f.executable, "-test.run=^TestHelperReferenceCrashController$")
	child.Env = append(os.Environ(), referenceCrashHelperEnv+"="+f.dir)
	child.Stdout, child.Stderr = logFile, logFile
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupReferenceCrashProcess(t, child, f.dir)
	})
	return child, logPath
}

func cleanupReferenceCrashProcess(t *testing.T, child *exec.Cmd, directory string) {
	t.Helper()
	if child.ProcessState == nil {
		// A failed test path did not reap the process. It may have already
		// exited, and Wait is expected to return its abnormal termination.
		_ = child.Process.Kill()
		_ = child.Wait()
	}
	if !referenceFileExists(directory, referenceReleaseFile) {
		if err := releaseReferenceProvider(directory); err != nil {
			t.Errorf("release interrupted provider during cleanup: %v", err)
		}
	}
}

func releaseReferenceProvider(directory string) error {
	return os.WriteFile(filepath.Join(directory, referenceReleaseFile), nil, 0o600)
}

func waitReferenceMarker(t *testing.T, ctx context.Context, directory, marker, logPath string) string {
	t.Helper()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		var value string
		err := referenceReadJSON(filepath.Join(directory, marker), &value)
		if err == nil && value != "" {
			return value
		}
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("read %s: value %q, %v", marker, value, err)
		}
		select {
		case <-ctx.Done():
			log, readErr := os.ReadFile(logPath)
			t.Fatalf("controller did not publish %s: %v, child output %s (read error %v)", marker, ctx.Err(), log, readErr)
		case <-ticker.C:
		}
	}
}

// TestHelperReferenceCrashController runs a normally configured controller in
// a child process so abrupt termination cannot be mistaken for Close.
func TestHelperReferenceCrashController(t *testing.T) {
	root := os.Getenv(referenceCrashHelperEnv)
	if root == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	controller := buildCrashReferenceController(t, root)
	defer func() {
		if err := controller.Close(); err != nil {
			t.Error(err)
		}
	}()
	controller.StartRunner(ctx, nil)
	defined := runReferenceOperation(t, ctx, controller, "server.define", referenceDefinition())
	assertReferenceResult(t, controller, defined, protocolstate.ServerUnprovisioned)
	accepted, replayed, err := acceptReferenceOperation(t, ctx, controller, "server.provision", referenceProvisionRequest())
	if err != nil || replayed {
		t.Fatalf("accept interrupted provision = replayed %v, %v", replayed, err)
	}
	path := filepath.Join(root, referenceOperationFile)
	if err := referenceWriteJSON(path, accepted.Record.OperationID); err != nil {
		t.Fatal(err)
	}
	waitReferenceOperation(t, ctx, controller, accepted.Record.OperationID)
	t.Fatal("controller unexpectedly received the held create response")
}

func buildCrashReferenceController(t *testing.T, directory string) *Runtime {
	t.Helper()
	configPath := filepath.Join(directory, "controller.yaml")
	value, err := config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	credentials := filepath.Join(directory, "credentials")
	controller, err := Build(context.Background(), value, configPath, Options{CredentialDirectory: credentials, ControllerVersion: "test-build"})
	if err != nil {
		t.Fatal(err)
	}
	return controller
}

func assertReferenceInterruptedCreate(t *testing.T, directory, operationID, providerKey string) {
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
	assertReferenceInFlightCreate(t, current.Record)
	reservation, err := durable.GetCapacityReservation(operationID)
	if err != nil || reservation.State != store.CapacityCreateOutcomeUnknown || reservation.ResourceKey != providerKey {
		t.Fatalf("capacity claim before provider reply = %+v, %v", reservation, err)
	}
}

func assertReferenceInFlightCreate(t *testing.T, operation store.OperationRecord) {
	t.Helper()
	step := referenceStep(t, operation, "create-instance")
	if operation.Status != protocolstate.OperationRunning || step.Status != protocolstate.StepRunning || step.Attempt != 1 {
		t.Fatalf("create attempt was not in flight at interruption: operation %s, step %s, attempt %d", operation.Status, step.Status, step.Attempt)
	}
	if len(step.Output) != 0 || len(operation.Result) != 0 {
		t.Fatalf("controller recorded a response before interruption: step %s, result %s", step.Output, operation.Result)
	}
}

func assertReferenceRecoveredCreate(t *testing.T, controller *Runtime, operationID string) {
	t.Helper()
	operation, err := controller.Store.GetOperation(operationID)
	if err != nil {
		t.Fatal(err)
	}
	step := referenceStep(t, operation.Record, "create-instance")
	if operation.Record.Status != protocolstate.OperationReconciling || step.Status != protocolstate.StepOutcomeUnknown || step.Attempt != 1 {
		t.Fatalf("startup did not recover the interrupted create: operation %s, step %s, attempt %d", operation.Record.Status, step.Status, step.Attempt)
	}
}

func assertReferenceCreateReconciled(t *testing.T, controller *Runtime, directory string, operation store.OperationRecord, key string) {
	t.Helper()
	step := referenceStep(t, operation, "create-instance")
	if step.Status != protocolstate.StepSucceeded || step.Attempt != 1 {
		t.Fatalf("recovered create was not completed in its original attempt: status %s, attempt %d", step.Status, step.Attempt)
	}
	calls := assertReferenceCalls(t, directory, "hosting", []string{
		"hosting.instance.create", "hosting.instance.find_by_resource_key",
		"hosting.instance.wait", "hosting.bootstrap.deliver", "hosting.bootstrap.inspect",
	})
	assertReferenceProviderKey(t, calls[0], key)
	assertReferenceProviderKey(t, calls[1], key)
	reservation, err := controller.Store.GetCapacityReservation(operation.OperationID)
	if err != nil || reservation.ProviderInstanceID != referenceVM || reservation.State != store.CapacityActive {
		t.Fatalf("reconciled capacity reservation = %+v, %v", reservation, err)
	}
}

func assertReferenceProviderKey(t *testing.T, call referenceCall, want string) {
	t.Helper()
	var input struct {
		ResourceKey string `json:"resource_key"`
	}
	if err := json.Unmarshal(call.Input, &input); err != nil || input.ResourceKey != want {
		t.Fatalf("%s resource key = %q, %v; want exactly %q", call.Capability, input.ResourceKey, err, want)
	}
}
