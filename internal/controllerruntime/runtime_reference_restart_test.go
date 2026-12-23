package controllerruntime

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const (
	referenceCrashHelperEnv = "GSC_REFERENCE_TEST_CRASH_CONTROLLER"
	referenceOperationFile  = "operation-id.json"
	referenceCrashWake      = "crash-wake-backup.json"
	referenceCrashDestroy   = "crash-destroy-request.json"
)

// TestReferenceControllerRestartReconcilesCreatedVM kills a controller
// process after the scripted provider created a VM but while its response
// is still withheld. The restarted controller uses the same bbolt store.
func TestReferenceControllerRestartReconcilesCreatedVM(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	f, operationID, providerKey := prepareReferenceInterruptedCreate(t, ctx)

	controller := f.open(t, false)
	cleanupReferenceController(t, controller)
	assertReferenceRecoveredCreate(t, controller, operationID)
	controller.StartRunner(ctx, nil)
	completed := waitReferenceOperation(t, ctx, controller, operationID)
	assertReferenceReady(t, controller, completed)
	assertReferenceCreateReconciled(t, controller, f.dir, completed, providerKey)
	assertReferenceCalls(t, f.dir, "execution", []string{"execution.unit.create", "execution.unit.start", "execution.unit.inspect"})
	assertReferenceCalls(t, f.dir, "game", []string{"game.install", "game.readiness.check"})
}

// TestReferenceControllerRestartSuspendsAfterDeploymentDrift ensures an
// interrupted create cannot be reconciled against a newly configured artifact.
func TestReferenceControllerRestartSuspendsAfterDeploymentDrift(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	f, operationID, providerKey := prepareReferenceInterruptedCreate(t, ctx)

	configText := f.configText(t, false)
	changed := strings.Replace(configText, referenceArtifactURI, "https://example.invalid/changed-paper.jar", 1)
	if changed == configText {
		t.Fatal("fixture did not change the deployment artifact")
	}
	controller := f.openConfig(t, changed)
	cleanupReferenceController(t, controller)
	recovered := assertReferenceRecoveredCreate(t, controller, operationID)
	controller.StartRunner(ctx, nil)
	suspended := waitReferenceOperationState(t, ctx, controller, operationID, protocolstate.OperationNeedsOperator)
	assertReferenceReconciliationSuspension(t, recovered, suspended)
	assertReferenceLock(t, controller.Store, operationID)
	assertReferenceUnknownCapacity(t, controller.Store, operationID, providerKey)
	assertReferenceNoRestartDispatch(t, f.dir, providerKey)
}

// TestReferenceControllerRestartSuspendsAfterOptOut proves the last opt-out
// removes support for new operations while preserving interrupted work.
func TestReferenceControllerRestartSuspendsAfterOptOut(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	f, operationID, providerKey := prepareReferenceInterruptedCreate(t, ctx)

	withoutOptIn, _, found := strings.Cut(f.configText(t, false), "      reference:\n")
	if !found {
		t.Fatal("fixture config has no reference opt-in to remove")
	}
	controller := f.openConfig(t, withoutOptIn)
	cleanupReferenceController(t, controller)
	assertReferenceOnlyDefineAdvertised(t, controller)
	assertReferenceOptOutReplayDenied(t, ctx, controller)

	recovered := assertReferenceRecoveredCreate(t, controller, operationID)
	controller.StartRunner(ctx, nil)
	suspended := waitReferenceOperationState(t, ctx, controller, operationID, protocolstate.OperationNeedsOperator)
	assertReferenceReconciliationSuspension(t, recovered, suspended)
	assertReferenceLock(t, controller.Store, operationID)
	assertReferenceUnknownCapacity(t, controller.Store, operationID, providerKey)
	assertReferenceNoRestartDispatch(t, f.dir, providerKey)
}

func assertReferenceOptOutReplayDenied(t *testing.T, ctx context.Context, controller *Runtime) {
	t.Helper()
	record, replayed, err := acceptReferenceOperation(t, ctx, controller, "server.provision", referenceProvisionRequest())
	if !errors.Is(err, ErrUnsupportedOperation) || replayed || record.Record.OperationID != "" {
		t.Fatalf("opted-out provision replay returned %q, replayed %v, error %v", record.Record.OperationID, replayed, err)
	}
}

func assertReferenceOnlyDefineAdvertised(t *testing.T, controller *Runtime) {
	t.Helper()
	if !controller.SupportsOperation("server.define") || !controller.SupportsServerOperation("server.define", referenceServer, referenceEnvironment) {
		t.Fatal("controller stopped supporting server.define after opting out")
	}
	for _, operation := range []string{"server.provision", "server.start", "server.stop", "server.backup", "server.restore", "server.destroy"} {
		if controller.SupportsOperation(operation) || controller.SupportsServerOperation(operation, referenceServer, referenceEnvironment) {
			t.Errorf("controller still advertises %s without a configured opt-in", operation)
		}
	}
}

func prepareReferenceInterruptedCreate(t *testing.T, ctx context.Context) (referenceFixture, string, string) {
	t.Helper()
	f := prepareReferenceFixture(t)
	value := f.load(t, f.configText(t, true))
	if err := Validate(value); err != nil {
		t.Fatalf("validate interrupted controller configuration: %v", err)
	}
	operationID, providerKey := interruptReferenceController(t, ctx, f)
	assertReferenceInterruptedCreate(t, f.dir, operationID, providerKey)
	return f, operationID, providerKey
}

func assertReferenceReconciliationSuspension(t *testing.T, recovered, suspended store.OperationRecord) {
	t.Helper()
	if !reflect.DeepEqual(suspended.Steps, recovered.Steps) {
		t.Fatalf("suspension modified the recovered steps: before %#v, after %#v", recovered.Steps, suspended.Steps)
	}
	if len(suspended.Result) != 0 || suspended.CompletedAt != nil {
		t.Fatalf("suspension recorded an operation result or completion: %s, %v", suspended.Result, suspended.CompletedAt)
	}
	var problem referenceDocument
	if err := json.Unmarshal(suspended.Error, &problem); err != nil {
		t.Fatalf("decode persisted reconciliation problem: %v", err)
	}
	want := referenceDocument{
		"code": "core.reconciliation.unavailable", "category": "safety_blocked",
		"message":      "The external outcome could not be reconciled automatically.",
		"operation_id": recovered.OperationID, "retryable": false,
		"recovery": referenceDocument{"action": "operator_review", "operator_required": true},
	}
	if !reflect.DeepEqual(problem, want) {
		t.Fatalf("persisted reconciliation problem = %v, want %v", problem, want)
	}
}

func assertReferenceNoRestartDispatch(t *testing.T, directory, providerKey string) {
	t.Helper()
	calls := assertReferenceCalls(t, directory, "hosting", []string{"hosting.instance.create"})
	assertReferenceProviderKey(t, calls[0], providerKey)
	assertReferenceCalls(t, directory, "execution", []string{})
	assertReferenceCalls(t, directory, "game", []string{})
}

func assertReferenceLock(t *testing.T, durable *store.BoltStore, operationID string) {
	t.Helper()
	scope := store.LogicalServerLockScope(referenceEnvironment, referenceServer)
	lock, err := durable.GetResourceLock(scope)
	if err != nil || lock.Scope != scope || lock.OperationID != operationID {
		t.Fatalf("durable server lock = %+v, %v; want original operation %q on %q", lock, err, operationID, scope)
	}
}

func interruptReferenceController(t *testing.T, ctx context.Context, f referenceFixture) (string, string) {
	t.Helper()
	child, logPath := startReferenceCrashProcess(t, ctx, f)
	operationID := waitReferenceMarker(t, ctx, f.dir, referenceOperationFile, logPath)
	providerKey := waitReferenceMarker(t, ctx, f.dir, referenceVMLedger, logPath)
	killReferenceController(t, child, logPath)
	// Reaping the controller closes its pipes. Require natural provider
	// shutdown on EOF; the release marker is only a failed-test fallback.
	shutdown, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	waitReferenceMarker(t, shutdown, f.dir, referenceProviderExit, logPath)
	return operationID, providerKey
}

func startReferenceCrashProcess(t *testing.T, ctx context.Context, f referenceFixture) (*exec.Cmd, string) {
	t.Helper()
	child, logPath := launchReferenceCrashProcess(t, ctx, f)
	t.Cleanup(func() {
		cleanupReferenceCrashProcess(t, child, f.dir)
	})
	return child, logPath
}

// killReferenceController kills the controller process and requires that the
// kill is what ended it, so a controller that had already crashed or exited
// is never mistaken for a killed one.
func killReferenceController(t *testing.T, child *exec.Cmd, logPath string) {
	t.Helper()
	killErr := child.Process.Kill()
	waitErr := child.Wait()
	if killErr != nil || !endedByKill(child.ProcessState) {
		log, readErr := os.ReadFile(logPath)
		t.Fatalf("controller was not ended by the kill: kill %v, wait %v\n%s (%v)", killErr, waitErr, log, readErr)
	}
}

// endedByKill reports whether Process.Kill ended the process. On Unix,
// killing a process that has exited but was not waited for succeeds, so only
// its signal tells. Windows refuses that kill and exits a killed process
// with code 1.
func endedByKill(state *os.ProcessState) bool {
	if state == nil {
		return false
	}
	if runtime.GOOS == "windows" {
		return state.ExitCode() == 1
	}
	return state.String() == "signal: killed"
}

// launchReferenceCrashProcess starts the crash helper controller. The
// caller registers its own cleanup.
func launchReferenceCrashProcess(t *testing.T, ctx context.Context, f referenceFixture) (*exec.Cmd, string) {
	t.Helper()
	return launchReferenceHelper(t, ctx, f, "TestHelperReferenceCrashController")
}

// launchReferenceHelper runs the test named helper as a controller process
// over f, with its output in a log file. The caller registers its own
// cleanup.
func launchReferenceHelper(t *testing.T, ctx context.Context, f referenceFixture, helper string) (*exec.Cmd, string) {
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
	child := exec.CommandContext(ctx, f.executable, "-test.run=^"+helper+"$")
	child.Env = append(os.Environ(), referenceCrashHelperEnv+"="+f.dir)
	child.Stdout, child.Stderr = logFile, logFile
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	return child, logPath
}

// reapReferenceChild kills and reaps a helper controller that a failed test
// path left running.
func reapReferenceChild(child *exec.Cmd) {
	if child.ProcessState != nil {
		return
	}
	// The process may have already exited, and Wait is expected to return
	// its abnormal termination, so neither error says anything about the test.
	_ = child.Process.Kill()
	_ = child.Wait()
}

func cleanupReferenceCrashProcess(t *testing.T, child *exec.Cmd, directory string) {
	t.Helper()
	reapReferenceChild(child)
	if !referenceFileExists(directory, referenceReleaseFile) {
		if err := releaseReferenceProvider(directory); err != nil {
			t.Errorf("release interrupted provider during cleanup: %v", err)
		}
	}
	if !referenceFileExists(directory, referenceVMLedger) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := pollReferenceMarker(ctx, filepath.Join(directory, referenceProviderExit)); err != nil {
		t.Errorf("wait for interrupted provider shutdown: %v", err)
	}
}

func releaseReferenceProvider(directory string) error {
	return os.WriteFile(filepath.Join(directory, referenceReleaseFile), nil, 0o600)
}

// referencePausedOutput keeps real framing while the controller is alive.
// FD 1 may receive SIGPIPE on Unix when the other process has died.
type referencePausedOutput struct {
	ctx       context.Context
	output    io.Writer
	directory string
}

func (w referencePausedOutput) Write(data []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	if referenceFileExists(w.directory, referenceReleaseFile) {
		return 0, io.ErrClosedPipe
	}
	return w.output.Write(data)
}

func TestReferencePausedOutputStopsWithoutWritingToClosedPipe(t *testing.T) {
	t.Run("transport EOF", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var output strings.Builder
		writer := referencePausedOutput{ctx: ctx, output: &output, directory: t.TempDir()}
		if _, err := writer.Write([]byte("initialized")); err != nil {
			t.Fatal(err)
		}
		cancel()
		assertReferencePausedOutputClosed(t, writer, context.Canceled)
		if output.String() != "initialized" {
			t.Fatalf("cancellation changed the underlying output: %q", output.String())
		}
	})
	t.Run("failed-test cleanup", func(t *testing.T) {
		var output strings.Builder
		writer := referencePausedOutput{ctx: context.Background(), output: &output, directory: t.TempDir()}
		if err := releaseReferenceProvider(writer.directory); err != nil {
			t.Fatal(err)
		}
		assertReferencePausedOutputClosed(t, writer, io.ErrClosedPipe)
		if output.Len() != 0 {
			t.Fatalf("release unexpectedly reached the underlying output: %q", output.String())
		}
	})
}

func assertReferencePausedOutputClosed(t *testing.T, writer referencePausedOutput, expected error) {
	t.Helper()
	written, err := writer.Write([]byte("unread response"))
	if written != 0 || !errors.Is(err, expected) {
		t.Fatalf("closed response channel wrote %d bytes, error %v; want 0 bytes and %v", written, err, expected)
	}
}

func waitReferenceMarker(t *testing.T, ctx context.Context, directory, marker, logPath string) string {
	t.Helper()
	value, err := pollReferenceMarker(ctx, filepath.Join(directory, marker))
	if err != nil {
		log, readErr := os.ReadFile(logPath)
		t.Fatalf("wait for %s: %v, child output %s (read error %v)", marker, err, log, readErr)
	}
	return value
}

func pollReferenceMarker(ctx context.Context, path string) (string, error) {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		var value string
		err := referenceReadJSON(path, &value)
		if err == nil {
			if value == "" {
				return "", errors.New("fixture marker is empty")
			}
			return value, nil
		}
		if !isReferenceMarkerPending(err) {
			return "", err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-ticker.C:
		}
	}
}

func isReferenceMarkerPending(err error) bool {
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	if runtime.GOOS != "windows" {
		return false
	}
	// MoveFileEx can briefly expose the destination while its handle is
	// still held. Retry sharing and lock violations while the caller waits.
	const errorSharingViolation = syscall.Errno(32)
	const errorLockViolation = syscall.Errno(33)
	return errors.Is(err, errorSharingViolation) || errors.Is(err, errorLockViolation)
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
	accepted, replayed, err := acceptKeyedReferenceOperation(t, ctx, controller, crashRequest(t, ctx, controller, root))
	if err != nil || replayed {
		t.Fatalf("accept interrupted operation = replayed %v, %v", replayed, err)
	}
	path := filepath.Join(root, referenceOperationFile)
	if err := referenceWriteJSON(path, accepted.Record.OperationID); err != nil {
		t.Fatal(err)
	}
	waitReferenceOperation(t, ctx, controller, accepted.Record.OperationID)
	t.Fatal("controller unexpectedly received the held response")
}

// crashRequest is the operation the helper is killed during: a destroy when
// the test wrote its request, a wake when it named a backup, or else the first
// provision of a new server.
func crashRequest(t *testing.T, ctx context.Context, controller *Runtime, root string) referenceRequest {
	t.Helper()
	if referenceFileExists(root, referenceCrashDestroy) {
		var destroy referenceDocument
		if err := referenceReadJSON(filepath.Join(root, referenceCrashDestroy), &destroy); err != nil {
			t.Fatal(err)
		}
		return referenceRequest{"server.destroy", "server.destroy", destroy}
	}
	if referenceFileExists(root, referenceCrashWake) {
		var backupID string
		if err := referenceReadJSON(filepath.Join(root, referenceCrashWake), &backupID); err != nil {
			t.Fatal(err)
		}
		return referenceWakeRequest(backupID)
	}
	defined := runReferenceOperation(t, ctx, controller, "server.define", referenceDefinition())
	assertReferenceResult(t, controller, defined, protocolstate.ServerUnprovisioned)
	return referenceRequest{"server.provision", "server.provision", referenceProvisionRequest()}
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

func assertReferenceInterruptedCreate(t *testing.T, directory, operationID, providerKey string) store.OperationRecord {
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
	assertReferenceLock(t, durable, operationID)
	assertReferenceUnknownCapacity(t, durable, operationID, providerKey)
	return current.Record
}

func assertReferenceUnknownCapacity(t *testing.T, durable *store.BoltStore, operationID, providerKey string) {
	t.Helper()
	reservation, err := durable.GetCapacityReservation(operationID)
	if err != nil || reservation.State != store.CapacityCreateOutcomeUnknown || reservation.ResourceKey != providerKey {
		t.Fatalf("capacity claim for the unknown create = %+v, %v", reservation, err)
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

func assertReferenceRecoveredCreate(t *testing.T, controller *Runtime, operationID string) store.OperationRecord {
	t.Helper()
	operation, err := controller.Store.GetOperation(operationID)
	if err != nil {
		t.Fatal(err)
	}
	step := referenceStep(t, operation.Record, "create-instance")
	if operation.Record.Status != protocolstate.OperationReconciling || step.Status != protocolstate.StepOutcomeUnknown || step.Attempt != 1 {
		t.Fatalf("startup did not recover the interrupted create: operation %s, step %s, attempt %d", operation.Record.Status, step.Status, step.Attempt)
	}
	return operation.Record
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

// A marker that became readable with malformed contents must fail as
// corrupted data. Only absence or a transient sharing violation may wait.
func TestReferenceMarkerRejectsCorruptPublishedValue(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "published.json")
	if err := os.WriteFile(marker, []byte(`{"incomplete":`), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var corrupt *json.SyntaxError
	if _, err := pollReferenceMarker(ctx, marker); !errors.As(err, &corrupt) {
		t.Fatalf("corrupt published marker returned %v, want JSON syntax error", err)
	}
}
