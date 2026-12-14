package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

type storedRestoreBackupTestOperations struct {
	store.OperationStore
	record store.OperationRecord
}

func (s storedRestoreBackupTestOperations) GetOperation(id string) (store.StoredOperation, error) {
	if id != s.record.OperationID {
		return store.StoredOperation{}, store.ErrNotFound
	}
	return store.StoredOperation{Record: s.record}, nil
}

func TestStoredRestoreBackupResolverBindsCompletedSource(t *testing.T) {
	schemas := workflowTestSchemas(t)
	server := restoreR3Server()
	server.InstanceRef = json.RawMessage(restoreR3OtherInstance)
	result := strings.Replace(string(restoreR3BackupResult()), "\"manifest_version\":\"1\"", "\"manifest_version\":\"2\"", 1)
	result = strings.Replace(result, "\"source_operation_id\":\"backup-op\"",
		"\"source_operation_id\":\"backup-1\",\"source_instance_ref\":"+restoreR3Instance, 1)
	tests := []struct {
		name      string
		change    func(*store.OperationRecord)
		wantError string
	}{
		{name: "historical source after current instance changes"},
		{name: "instance pinned by a completed inspection", change: backupSourceInspection("hosting.instance.inspect", protocolstate.StepSucceeded)},
		{name: "uncompleted source inspection", change: backupSourceInspection("hosting.instance.inspect", protocolstate.StepPending), wantError: "stored backup result does not carry complete verification for its recorded source"},
		{name: "source step has a different capability", change: backupSourceInspection("hosting.instance.wait", protocolstate.StepSucceeded), wantError: "stored backup result does not carry complete verification for its recorded source"},
		{name: "wrong operation type", change: func(r *store.OperationRecord) { r.OperationType = "server.stop" }, wantError: "selected operation is not a completed backup of this server and environment"},
		{name: "not verified yet", change: func(r *store.OperationRecord) { r.Status = protocolstate.OperationRunning }, wantError: "selected operation is not a completed backup of this server and environment"},
		{name: "different environment", change: func(r *store.OperationRecord) { r.Target.EnvironmentID = "production" }, wantError: "selected operation is not a completed backup of this server and environment"},
		{name: "different server", change: func(r *store.OperationRecord) { r.Target.ServerID = "other-server" }, wantError: "selected operation is not a completed backup of this server and environment"},
		{name: "different source operation", change: replaceBackupResult("\"source_operation_id\":\"backup-1\"", "\"source_operation_id\":\"another-backup\""), wantError: "stored backup result does not carry complete verification for its recorded source"},
		{name: "different source instance", change: replaceBackupResult(restoreR3Instance, restoreR3OtherInstance), wantError: "stored backup result does not carry complete verification for its recorded source"},
		{name: "partial result", change: replaceBackupResult("\"partial\":false", "\"partial\":true"), wantError: "stored backup result does not carry complete verification for its recorded source"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			record := storedRestoreBackupRecord("backup-1", schemas.ProtocolVersion(), server)
			record.Target.InstanceRef = json.RawMessage(restoreR3Instance)
			record.Status, record.Result = protocolstate.OperationSucceeded, json.RawMessage(result)
			if tc.change != nil {
				tc.change(&record)
			}
			resolver, err := NewStoredRestoreBackupResolver(storedRestoreBackupTestOperations{record: record}, schemas, &restoreR3Backups{})
			if err != nil {
				t.Fatal(err)
			}
			verified, err := resolver.ResolveServerRestoreBackup(t.Context(), server, server.StorageProfile, "backup-1")
			assertStoredRestoreBackupLookup(t, verified, err, record.Result, tc.wantError)
		})
	}
}

func TestStoredRestoreBackupResolverRequiresExactSelection(t *testing.T) {
	resolver, err := NewStoredRestoreBackupResolver(storedRestoreBackupTestOperations{}, workflowTestSchemas(t), &restoreR3Backups{})
	if err != nil {
		t.Fatal(err)
	}
	server := restoreR3Server()
	if _, err := resolver.ResolveServerRestoreBackup(t.Context(), server, server.StorageProfile, "missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing backup = %v, want not found", err)
	}
	if _, err := resolver.ResolveServerRestoreBackup(t.Context(), server, "another-profile", "backup-1"); err == nil ||
		err.Error() != "restore requires an exact backup ID and the server's storage profile" {
		t.Fatalf("mismatched profile = %v, want exact profile refusal", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := resolver.ResolveServerRestoreBackup(ctx, server, server.StorageProfile, "missing"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled lookup = %v, want cancellation", err)
	}
}

func replaceBackupResult(before, after string) func(*store.OperationRecord) {
	return func(record *store.OperationRecord) {
		record.Result = json.RawMessage(strings.Replace(string(record.Result), before, after, 1))
	}
}

func storedRestoreBackupRecord(id, version string, server store.LogicalServer) store.OperationRecord {
	return store.OperationRecord{
		OperationID: id, OperationType: "server.backup", ProtocolVersion: version, ActorID: "operator-1",
		Target:         store.OperationTarget{ServerID: server.ServerID, EnvironmentID: server.EnvironmentID, InstanceRef: server.InstanceRef},
		IdempotencyKey: "seed-restore-source", RequestFingerprint: "sha256:" + strings.Repeat("a", 64),
		RequestSnapshot: store.RequestSnapshot{OperationType: "server.backup", Parameters: json.RawMessage("{\"backup_profile\":\"offline\"}")},
	}
}

func seedStoredRestoreBackup(t *testing.T, operations *store.BoltStore, version string, result json.RawMessage) {
	t.Helper()
	seedStoredBackup(t, operations, storedBackupSeed{id: "backup-1", version: version, result: result, proof: 27})
}

type storedBackupSeed struct {
	id, version string
	result      json.RawMessage
	proof       byte
}

// seedStoredBackup stores a completed backup of the stopped test server and
// its stopped -> backing_up -> stopped history, as the backup workflow does.
func seedStoredBackup(t *testing.T, operations *store.BoltStore, seed storedBackupSeed) {
	t.Helper()
	server, err := operations.GetLogicalServer(startTestEnvID, startTestServerID)
	if err != nil {
		t.Fatal(err)
	}
	record := storedRestoreBackupRecord(seed.id, seed.version, server.Record)
	record.IdempotencyKey = "seed-" + seed.id
	accepted, _, err := operations.AcceptOperation(record, testProof(seed.proof), []string{store.LogicalServerLockScope(startTestEnvID, startTestServerID)})
	if err != nil {
		t.Fatal(err)
	}
	accepted, err = operations.CaptureBackupInitialState(accepted.Record.OperationID, accepted.Revision)
	if err != nil {
		t.Fatal(err)
	}
	accepted.Record.Status = protocolstate.OperationRunning
	server.Record.LifecycleState = protocolstate.ServerBackingUp
	running, backingUp, err := operations.UpdateOperationAndLogicalServer(accepted.Revision, accepted.Record, server.Revision, server.Record)
	if err != nil {
		t.Fatal(err)
	}
	running.Record.Status, running.Record.Result = protocolstate.OperationSucceeded, seed.result
	backingUp.Record.LifecycleState = protocolstate.ServerStopped
	if _, _, err := operations.UpdateOperationAndLogicalServer(running.Revision, running.Record, backingUp.Revision, backingUp.Record); err != nil {
		t.Fatal(err)
	}
}

func assertStoredRestoreBackupLookup(t *testing.T, verified VerifiedProvisionBackup, err error, wantResult json.RawMessage, wantError string) {
	t.Helper()
	if wantError != "" {
		if err == nil || err.Error() != wantError {
			t.Fatalf("lookup error = %v, want %s", err, wantError)
		}
		if verified.IntegrityVerified || len(verified.Result) != 0 {
			t.Fatalf("refused lookup returned evidence: %+v", verified)
		}
		return
	}
	if err != nil || !verified.IntegrityVerified || !equalJSON(verified.Result, wantResult) {
		t.Fatalf("lookup = %+v, %v; want exact verified result", verified, err)
	}
}

func reopenRestoreTestStore(t *testing.T, operations *store.BoltStore, path string) *store.BoltStore {
	t.Helper()
	if err := operations.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	return reopened
}

func backupSourceInspection(capability string, status protocolstate.StepStatus) func(*store.OperationRecord) {
	return func(record *store.OperationRecord) {
		record.Target.InstanceRef = nil
		record.Steps = []store.OperationStep{{
			StepID: backupInspectInstanceStep, CapabilityName: capability, Status: status,
			Input: json.RawMessage("{\"instance_ref\":" + restoreR3Instance + "}"),
		}}
	}
}
