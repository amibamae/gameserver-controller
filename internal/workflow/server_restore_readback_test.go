package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

func TestStagedRestoreUsesExactReadbackAfterRestart(t *testing.T) {
	for _, test := range []struct {
		name          string
		wrongVersion  bool
		corruptStage  bool
		retryReadback bool
		wantStatus    protocolstate.OperationStatus
		wantCalls     int
	}{
		{name: "verified readback", wantStatus: protocolstate.OperationSucceeded, wantCalls: 1},
		{name: "retry uncertain readback", retryReadback: true, wantStatus: protocolstate.OperationSucceeded, wantCalls: 1},
		{name: "wrong result version", wrongVersion: true, wantStatus: protocolstate.OperationFailed},
		{name: "corrupt staged bytes", corruptStage: true, wantStatus: protocolstate.OperationFailed},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newRestorePlanTestFixture(t)
			broker := brokerR3New(t, 128)
			operation, storage := prepareStagedRestore(t, fixture, broker, test.wrongVersion, test.retryReadback)
			wantReads := 1
			if test.retryReadback {
				wantReads = 2
			}
			readback := advanceThroughRestoreReadback(t, fixture, operation.OperationID, wantReads)
			if test.corruptStage {
				path, _ := brokerR3Paths(t, broker, operation.OperationID, readback, readback.StepID)
				if err := os.WriteFile(path, []byte("y"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			restartRestoreStaging(t, fixture, broker)
			completed, err := stagedRestoreEngine(t, fixture).Run(context.Background(), operation.OperationID)
			if err != nil {
				fixture.reportRestoreRunFailure(t, operation.OperationID, err)
			}
			assertStagedRestoreOutcome(t, fixture, completed, storage, test.wantStatus, test.wantCalls, wantReads)
		})
	}
}

type stagedRestoreStorage struct {
	*fakeadapter.Scripted
	data string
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
	return s.Scripted.Invoke(ctx, request)
}

type stagedRestoreBackupResolver struct{ ServerRestoreBackupResolver }

func (stagedRestoreBackupResolver) OpenServerRestoreBackupObject(context.Context, store.LogicalServer, string, json.RawMessage) (io.ReadCloser, error) {
	return nil, errors.New("legacy object opener used during staged restore")
}

func prepareStagedRestore(t *testing.T, fixture *restorePlanTestFixture, broker *FileServerBackupTransferBroker, wrongVersion, retryReadback bool) (store.OperationRecord, *stagedRestoreStorage) {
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
	scriptStagedRestoreReadback(t, storage, readback, wrongVersion, retryReadback)
	if _, _, err := fixture.operationStore.AcceptOperation(operation, testProof(88), []string{store.LogicalServerLockScope(startTestEnvID, startTestServerID)}); err != nil {
		t.Fatal(err)
	}
	return operation, storage
}

func registerStagedRestoreStorage(t *testing.T, fixture *restorePlanTestFixture) *stagedRestoreStorage {
	t.Helper()
	prefix := "urn:gameserver-controller:" + fixture.version + ":storage:"
	script := fakeadapter.New(adapter.Descriptor{
		AdapterID: fixture.profile.StorageAdapterID, Category: adapter.CategoryStorage, DisplayName: "scripted storage",
		ImplementationVersion: "test-1", ProtocolVersions: []string{fixture.version}, ContractVersions: []string{"1"},
		RequiredPermissions: []string{}, StreamTransportProfiles: []string{"local-unix-stream-v1"},
		Capabilities: []adapter.Capability{{
			Name: "storage.object.get", Version: "1", InputSchemaURI: prefix + "object-get-input", OutputSchemaURI: prefix + "object-get-output",
			RequiredPermissions: []string{}, Constraints: map[string]any{"stream_transfer_direction": "adapter_to_controller"},
		}},
	})
	storage := &stagedRestoreStorage{Scripted: script, data: fixture.backupBytes}
	if err := fixture.registry.Register(storage); err != nil {
		t.Fatal(err)
	}
	return storage
}

func scriptStagedRestoreReadback(t *testing.T, storage *stagedRestoreStorage, step store.OperationStep, wrongVersion, retryReadback bool) {
	t.Helper()
	object := decodeObject(stepField(step.Input, "object_ref"))
	if object["version_id"] != "v1" {
		t.Fatalf("planned storage object = %v", object)
	}
	if wrongVersion {
		object["version_id"] = "different-version"
	}
	output := brokerR3JSON(t, map[string]any{
		"object_ref": object, "bytes_sent": len(storage.data), "transfer_state": "complete",
		"computed_checksum": stepField(step.Input, "expected_checksum"), "observed_at": time.Now().UTC(),
	})
	completed := fakeadapter.Reply{Outcome: adapter.OutcomeCompleted, Output: output, ObservedAt: time.Now().UTC()}
	replies := []fakeadapter.Reply{completed}
	if retryReadback {
		unknown := completed
		unknown.Outcome = adapter.OutcomeUnknown
		replies = append([]fakeadapter.Reply{unknown}, replies...)
	}
	if err := storage.SetScript("storage.object.get", replies...); err != nil {
		t.Fatal(err)
	}
}

func advanceThroughRestoreReadback(t *testing.T, fixture *restorePlanTestFixture, operationID string, wantAttempt int) store.OperationStep {
	t.Helper()
	engine := stagedRestoreEngine(t, fixture)
	for range 7 {
		current, err := engine.Advance(context.Background(), operationID)
		if err != nil {
			fixture.reportRestoreRunFailure(t, operationID, err)
		}
		readback := operationStep(current.Record, restoreReadbackStepID(0))
		if readback.Status == protocolstate.StepSucceeded {
			if readback.Attempt != wantAttempt || operationStep(current.Record, restoreApplyStep).Status != protocolstate.StepPending {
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

func restartRestoreStaging(t *testing.T, fixture *restorePlanTestFixture, prior *FileServerBackupTransferBroker) {
	t.Helper()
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

func assertStagedRestoreOutcome(t *testing.T, fixture *restorePlanTestFixture, completed store.StoredOperation, storage *stagedRestoreStorage, want protocolstate.OperationStatus, wantApplyCalls, wantReadCalls int) {
	t.Helper()
	if completed.Record.Status != want {
		fixture.reportIncompleteRestore(t, completed)
	}
	calls := storage.Calls()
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
	if applyCalls != wantApplyCalls {
		t.Fatalf("game.restore calls = %d, want %d", applyCalls, wantApplyCalls)
	}
	if want == protocolstate.OperationSucceeded {
		fixture.assertStoppedServerProjection(t)
	}
}
