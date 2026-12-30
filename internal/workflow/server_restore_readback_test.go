package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
	bolt "go.etcd.io/bbolt"
)

type stagedRestoreCase struct {
	name          string
	wrongVersion  bool
	corruptStage  bool
	retryReadback bool
	missingBroker bool
	staleRuntime  bool
	interruptRead bool
	wantErrorCode string
	wantStatus    protocolstate.OperationStatus
}

func TestStagedRestoreUsesExactReadbackAfterRestart(t *testing.T) {
	for _, test := range []stagedRestoreCase{
		{name: "verified readback", wantStatus: protocolstate.OperationSucceeded},
		{name: "retry uncertain readback", retryReadback: true, wantStatus: protocolstate.OperationSucceeded},
		{name: "wrong result version", wrongVersion: true, wantStatus: protocolstate.OperationFailed},
		{name: "corrupt staged bytes", corruptStage: true, wantStatus: protocolstate.OperationFailed, wantErrorCode: "core.restore.readback_unusable"},
		{name: "stale stopped observation", staleRuntime: true, wantStatus: protocolstate.OperationFailed, wantErrorCode: "core.restore.runtime_unconfirmed"},
		{name: "broker missing after restart", missingBroker: true, wantStatus: protocolstate.OperationNeedsOperator},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newRestorePlanTestFixture(t)
			initial := restoreTestLogicalServer(t, fixture)
			broker := brokerR3New(t, 1)
			operation, storage := prepareStagedRestore(t, fixture, broker, test)
			readback := advanceToRestoreReadback(t, fixture, operation.OperationID, test)
			if got := len(fixture.execution.Calls()); got != 0 {
				t.Fatalf("runtime inspection ran before storage readback, calls=%d", got)
			}
			if test.corruptStage {
				path, _ := brokerR3Paths(t, broker, operation.OperationID, readback, readback.StepID)
				if err := os.WriteFile(path, []byte("y"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			restartRestoreStaging(t, fixture, broker, readback, test.missingBroker)
			if test.staleRuntime {
				scriptStaleRestoreRuntime(t, fixture)
			}
			completed, err := stagedRestoreEngine(t, fixture).Run(context.Background(), operation.OperationID)
			if err != nil {
				fixture.reportRestoreRunFailure(t, operation.OperationID, err)
			}
			assertStagedRestoreOutcome(t, fixture, completed, storage, test)
			assertRestoreStagingRetention(t, broker, completed.Record)
			if test.wantStatus != protocolstate.OperationSucceeded {
				assertUnchangedRestoreTarget(t, fixture, completed, initial, test.wantErrorCode)
			}
		})
	}
}

func TestStagedRestoreRetriesInterruptedStorageRead(t *testing.T) {
	fixture := newRestorePlanTestFixture(t)
	broker := brokerR3New(t, 1)
	test := stagedRestoreCase{interruptRead: true, wantStatus: protocolstate.OperationSucceeded}
	operation, storage := prepareStagedRestore(t, fixture, broker, test)
	readback := interruptRestoreRead(t, fixture, storage, operation.OperationID)
	installReopenedRestoreStore(t, fixture)
	bindRestartedRestoreStaging(t, fixture, broker, readback, false)

	completed, err := stagedRestoreEngine(t, fixture).Run(context.Background(), operation.OperationID)
	if err != nil {
		fixture.reportRestoreRunFailure(t, operation.OperationID, err)
	}
	got := operationStep(completed.Record, readback.StepID)
	if got.Status != protocolstate.StepSucceeded || got.Attempt != 2 {
		t.Fatalf("restarted storage read status=%s attempt=%d, want succeeded attempt 2", got.Status, got.Attempt)
	}
	assertStagedRestoreOutcome(t, fixture, completed, storage, test)
	assertRestoreStagingRetention(t, broker, completed.Record)
}

func interruptRestoreRead(t *testing.T, fixture *restorePlanTestFixture, storage *stagedRestoreStorage, operationID string) store.OperationStep {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), backupEngineLimit)
	defer cancel()
	staged := make(chan struct{})
	reply := make(chan struct{})
	storage.beforeReply = func(ctx context.Context) error {
		close(staged)
		select {
		case <-reply:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	engine := stagedRestoreEngine(t, fixture)
	stopped := make(chan error, 1)
	go func() {
		_, err := engine.Run(ctx, operationID)
		stopped <- err
	}()
	select {
	case <-staged:
	case err := <-stopped:
		t.Fatalf("engine returned before the readback boundary: %v", err)
	case <-ctx.Done():
		t.Fatal("storage adapter did not reach the readback boundary")
	}
	readback := assertInFlightRestoreRead(t, fixture, operationID)
	if err := fixture.operationStore.Close(); err != nil {
		t.Fatal(err)
	}
	close(reply)
	select {
	case err := <-stopped:
		if !errors.Is(err, bolt.ErrDatabaseNotOpen) {
			t.Fatalf("closed controller recorded a response or failed unexpectedly: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("old engine did not exit after its store closed")
	}
	storage.beforeReply = nil
	return readback
}

func assertInFlightRestoreRead(t *testing.T, fixture *restorePlanTestFixture, operationID string) store.OperationStep {
	t.Helper()
	running, err := fixture.operationStore.GetOperation(operationID)
	if err != nil {
		t.Fatal(err)
	}
	readback := operationStep(running.Record, restoreReadbackStepID(0))
	apply := operationStep(running.Record, restoreApplyStep)
	if readback.Status != protocolstate.StepRunning || readback.Attempt != 1 || apply.Status != protocolstate.StepPending {
		t.Fatalf("expected durable readback attempt 1 before apply, got %s/%d and %s", readback.Status, readback.Attempt, apply.Status)
	}
	return readback
}

func installReopenedRestoreStore(t *testing.T, fixture *restorePlanTestFixture) {
	t.Helper()
	reopened, err := store.OpenBolt(fixture.storePath)
	if err != nil {
		t.Fatal(err)
	}
	fixture.operationStore = reopened
}

type stagedRestoreStorage struct {
	*fakeadapter.Scripted
	data        string
	beforeReply func(context.Context) error
}

func (s *stagedRestoreStorage) Invoke(ctx context.Context, request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	references := request.Params.RequestContext.StreamTransfers
	if len(references) != 1 {
		return adapter.InvokeResponse{}, errors.New("expected one restore readback stream")
	}
	stream, err := request.Params.RequestContext.CreateStream(references[0].TransferID)
	if err != nil {
		return adapter.InvokeResponse{}, err
	}
	_, writeErr := io.WriteString(stream, s.data)
	if err := errors.Join(writeErr, stream.Close()); err != nil {
		return adapter.InvokeResponse{}, err
	}
	if s.beforeReply != nil {
		if err := s.beforeReply(ctx); err != nil {
			return adapter.InvokeResponse{}, err
		}
	}
	return s.Scripted.Invoke(ctx, request)
}

type stagedRestoreBackupResolver struct{ ServerRestoreBackupResolver }

func (stagedRestoreBackupResolver) OpenServerRestoreBackupObject(context.Context, store.LogicalServer, string, json.RawMessage) (io.ReadCloser, error) {
	return nil, errors.New("legacy object opener used during staged restore")
}

func prepareStagedRestore(t *testing.T, fixture *restorePlanTestFixture, broker *FileServerBackupTransferBroker, test stagedRestoreCase) (store.OperationRecord, *stagedRestoreStorage) {
	t.Helper()
	legacyOperation, legacyPlan := fixture.defaultPlan(t)
	fixture.verifyBackupStream(t, legacyOperation, legacyPlan)
	operation := fixture.newOperation("restore-e2e", string(legacyOperation.RequestSnapshot.Parameters))
	operation.IdempotencyKey = "staged-restore-key"
	operation.RequestFingerprint = "sha256:" + strings.Repeat("c", 64)
	operation.Target.InstanceRef = json.RawMessage(startTestInstance)
	legacyOperation.Steps = legacyPlan
	fixture.scriptRestore(t, legacyOperation)

	storage := registerStagedRestoreStorage(t, fixture)
	configured, err := fixture.workflow.WithStagedReadbacks(broker)
	if err != nil {
		t.Fatal(err)
	}
	fixture.workflow = configured
	configured.backups = stagedRestoreBackupResolver{configured.backups}
	operation.Steps, err = configured.BuildPlan(context.Background(), operation)
	if err != nil {
		t.Fatal(err)
	}
	readback := operationStep(operation, restoreReadbackStepID(0))
	scriptStagedRestoreReadback(t, storage, readback, "v1", test)
	if _, _, err := fixture.operationStore.AcceptOperation(operation, testProof(88), []string{store.LogicalServerLockScope(startTestEnvID, startTestServerID)}); err != nil {
		t.Fatal(err)
	}
	return operation, storage
}

func registerStagedRestoreStorage(t *testing.T, fixture *restorePlanTestFixture) *stagedRestoreStorage {
	t.Helper()
	return registerStagedStorage(t, fixture.registry, fixture.version, &stagedRestoreStorage{data: fixture.backupBytes}, fixture.profile.StorageAdapterID)
}

// registerStagedStorage registers a scripted storage adapter that writes
// storage.data to its controller-provided readback stream.
func registerStagedStorage(t *testing.T, registry *adapter.Registry, version string, storage *stagedRestoreStorage, adapterID string) *stagedRestoreStorage {
	t.Helper()
	prefix := "urn:gameserver-controller:" + version + ":storage:"
	storage.Scripted = fakeadapter.New(adapter.Descriptor{
		AdapterID: adapterID, Category: adapter.CategoryStorage, DisplayName: "scripted storage",
		ImplementationVersion: "test-1", ProtocolVersions: []string{version}, ContractVersions: []string{"1"},
		RequiredPermissions: []string{}, StreamTransportProfiles: []string{"local-unix-stream-v1"},
		Capabilities: []adapter.Capability{{
			Name: "storage.object.get", Version: "1", InputSchemaURI: prefix + "object-get-input", OutputSchemaURI: prefix + "object-get-output",
			RequiredPermissions: []string{}, Constraints: map[string]any{"stream_transfer_direction": "adapter_to_controller"},
		}},
	})
	if err := registry.Register(storage); err != nil {
		t.Fatal(err)
	}
	return storage
}

func scriptStagedRestoreReadback(t *testing.T, storage *stagedRestoreStorage, step store.OperationStep, version string, test stagedRestoreCase) {
	t.Helper()
	object := decodeObject(stepField(step.Input, "object_ref"))
	if object["version_id"] != version {
		t.Fatalf("planned storage object = %v", object)
	}
	if test.wrongVersion {
		object["version_id"] = "different-version"
	}
	output := brokerR3JSON(t, map[string]any{
		"object_ref": object, "bytes_sent": len(storage.data), "transfer_state": "complete",
		"computed_checksum": stepField(step.Input, "expected_checksum"), "observed_at": time.Now().UTC(),
	})
	completed := fakeadapter.Reply{Outcome: adapter.OutcomeCompleted, Output: output, ObservedAt: time.Now().UTC()}
	replies := []fakeadapter.Reply{completed}
	if test.interruptRead {
		replies = append(replies, completed)
	}
	if test.retryReadback {
		unknown := completed
		unknown.Outcome = adapter.OutcomeUnknown
		replies = append([]fakeadapter.Reply{unknown}, replies...)
	}
	if err := storage.SetScript("storage.object.get", replies...); err != nil {
		t.Fatal(err)
	}
}

func advanceToRestoreReadback(t *testing.T, fixture *restorePlanTestFixture, operationID string, test stagedRestoreCase) store.OperationStep {
	t.Helper()
	engine := stagedRestoreEngine(t, fixture)
	for range 7 {
		current, err := engine.Advance(context.Background(), operationID)
		if err != nil {
			fixture.reportRestoreRunFailure(t, operationID, err)
		}
		readback := operationStep(current.Record, restoreReadbackStepID(0))
		if test.wrongVersion && readback.Status == protocolstate.StepFailed {
			if stepFieldString(readback.Error, "code") != "core.workflow.step_postcondition_failed" {
				t.Fatalf("wrong-version result not rejected as invalid readback evidence: %s", readback.Error)
			}
			return readback
		}
		if readback.Status == protocolstate.StepSucceeded {
			if readback.Attempt != test.wantReadCalls() || operationStep(current.Record, restoreApplyStep).Status != protocolstate.StepPending {
				t.Fatalf("unexpected dispatch state at readback boundary: %+v", readback)
			}
			return readback
		}
		if runSettled(current.Record.Status) {
			fixture.reportIncompleteRestore(t, current)
		}
	}
	t.Fatal("restore never reached its durable readback boundary")
	return store.OperationStep{}
}

func restartRestoreStaging(t *testing.T, fixture *restorePlanTestFixture, prior *FileServerBackupTransferBroker, readback store.OperationStep, missingBroker bool) {
	t.Helper()
	fixture.operationStore = reopenRestoreTestStore(t, fixture.operationStore, fixture.storePath)
	bindRestartedRestoreStaging(t, fixture, prior, readback, missingBroker)
}

func bindRestartedRestoreStaging(t *testing.T, fixture *restorePlanTestFixture, prior *FileServerBackupTransferBroker, readback store.OperationStep, missingBroker bool) {
	t.Helper()
	t.Cleanup(func() { _ = fixture.operationStore.Close() })
	fixture.workflow.servers = fixture.operationStore
	resolver, err := NewStoredRestoreBackupResolver(fixture.operationStore, fixture.schemas,
		staticServerRestoreBackupResolver{object: stepField(readback.Input, "object_ref"), data: fixture.backupBytes})
	if err != nil {
		t.Fatal(err)
	}
	fixture.workflow.backups = resolver
	if missingBroker {
		fixture.workflow.readbacks = nil
		return
	}
	fixture.workflow.backups = stagedRestoreBackupResolver{resolver}
	restarted := &FileServerBackupTransferBroker{root: prior.root, maxStagingBytes: prior.maxStagingBytes,
		transferLifetime: prior.transferLifetime, artifactLifetime: prior.artifactLifetime}
	configured, err := fixture.workflow.WithStagedReadbacks(restarted)
	if err != nil {
		t.Fatal(err)
	}
	fixture.workflow = configured
}

func stagedRestoreEngine(t *testing.T, fixture *restorePlanTestFixture) *Engine {
	t.Helper()
	definitions := NewDefinitions()
	if err := definitions.Register("server.restore", fixture.workflow); err != nil {
		t.Fatal(err)
	}
	engine, err := NewEngine(fixture.operationStore, fixture.registry, fixture.schemas, definitions, &testResumeAuthorizer{}, time.Minute, 3)
	if err != nil {
		t.Fatal(err)
	}
	return engine
}

func scriptStaleRestoreRuntime(t *testing.T, fixture *restorePlanTestFixture) {
	t.Helper()
	stale := time.Now().UTC().Add(-5 * time.Minute).Format(time.RFC3339Nano)
	output := json.RawMessage(fmt.Sprintf(`{"unit_ref":%s,"state":"stopped","observed_at":%q}`, startTestUnit, stale))
	if err := fixture.execution.SetScript("execution.unit.inspect", fakeadapter.Reply{Outcome: adapter.OutcomeCompleted, Output: output, ObservedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
}

func (test stagedRestoreCase) wantReadCalls() int {
	if test.retryReadback || test.interruptRead {
		return 2
	}
	return 1
}

func assertStagedRestoreOutcome(t *testing.T, fixture *restorePlanTestFixture, completed store.StoredOperation, storage *stagedRestoreStorage, test stagedRestoreCase) {
	t.Helper()
	if completed.Record.Status != test.wantStatus {
		fixture.reportIncompleteRestore(t, completed)
	}
	calls := storage.Calls()
	wantReadCalls := test.wantReadCalls()
	if len(calls) != wantReadCalls {
		t.Fatalf("storage readback calls = %d, want %d", len(calls), wantReadCalls)
	}
	for _, call := range calls {
		if stepFieldString(stepField(call.Params.Input, "object_ref"), "version_id") != "v1" {
			t.Fatal("storage readback did not request the exact object version")
		}
	}
	applyCalls := 0
	for _, call := range fixture.gameScript.Calls() {
		if call.Params.Capability == "game.restore" {
			applyCalls++
		}
	}
	wantApplyCalls := 0
	if test.wantStatus == protocolstate.OperationSucceeded {
		wantApplyCalls = 1
		fixture.assertStoppedServerProjection(t)
	}
	if applyCalls != wantApplyCalls {
		t.Fatalf("game.restore calls = %d, want %d", applyCalls, wantApplyCalls)
	}
}

func restoreTestLogicalServer(t *testing.T, fixture *restorePlanTestFixture) store.LogicalServer {
	t.Helper()
	server, err := fixture.operationStore.GetLogicalServer(startTestEnvID, startTestServerID)
	if err != nil {
		t.Fatal(err)
	}
	return server.Record
}

func assertUnchangedRestoreTarget(t *testing.T, fixture *restorePlanTestFixture, completed store.StoredOperation, initial store.LogicalServer, wantCode string) {
	t.Helper()
	if wantCode != "" && stepFieldString(completed.Record.Error, "code") != wantCode {
		t.Fatalf("restore refusal = %s, want %s", completed.Record.Error, wantCode)
	}
	apply := operationStep(completed.Record, restoreApplyStep)
	if apply.Status != protocolstate.StepPending || apply.Attempt != 0 {
		t.Fatalf("apply was claimed despite unverified data: %s at attempt %d", apply.Status, apply.Attempt)
	}
	if protocolstate.IsTerminalOperation(completed.Record.Status) {
		scope := store.LogicalServerLockScope(initial.EnvironmentID, initial.ServerID)
		if _, err := fixture.operationStore.GetResourceLock(scope); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("pre-apply failure did not release the logical server lock: %v", err)
		}
	}
	server := restoreTestLogicalServer(t, fixture)
	if server.LifecycleState != initial.LifecycleState || server.DataGenerationID != initial.DataGenerationID || server.DataGenerationStatus != initial.DataGenerationStatus {
		t.Fatal("restore refused before apply but changed the target state or generation")
	}
}

func assertRestoreStagingRetention(t *testing.T, broker *FileServerBackupTransferBroker, operation store.OperationRecord) {
	t.Helper()
	_, err := os.Stat(broker.operationDirectory(operation.OperationID))
	if protocolstate.IsTerminalOperation(operation.Status) {
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("terminal restore did not release the staging budget: %v", err)
		}
	} else if err != nil {
		t.Fatalf("nonterminal restore did not retain its staged evidence: %v", err)
	}
}

func TestLegacyRestorePlanKeepsItsOriginalSourceWithStagingConfigured(t *testing.T) {
	fixture := newRestorePlanTestFixture(t)
	operation, plan := fixture.defaultPlan(t)
	configured, err := fixture.workflow.WithStagedReadbacks(brokerR3New(t, 128))
	if err != nil {
		t.Fatal(err)
	}
	fixture.workflow = configured
	fixture.verifyBackupStream(t, operation, plan)
}
