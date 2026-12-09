package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

func TestStoredDestroyBackupResolverRejectsIneligibleEvidence(t *testing.T) {
	schemas := workflowTestSchemas(t)
	for _, test := range []struct {
		name             string
		change           func(*store.OperationRecord, *store.LogicalServer)
		wantErr          string
		allowVersionless bool
	}{
		{name: "current offline backup"},
		{name: "source from successful hosting inspection", change: func(record *store.OperationRecord, _ *store.LogicalServer) {
			backupSourceInspection("hosting.instance.inspect", protocolstate.StepSucceeded)(record)
		}},
		{name: "replacement instance", change: func(_ *store.OperationRecord, server *store.LogicalServer) {
			server.InstanceRef = json.RawMessage(restoreR3OtherInstance)
		}, wantErr: "stored backup does not prove the current generation of the exact instance"},
		{name: "new current generation", change: func(_ *store.OperationRecord, server *store.LogicalServer) {
			server.DataGenerationID = "new-generation"
		}, wantErr: "stored backup does not prove the current generation of the exact instance"},
		{name: "unknown generation", change: func(_ *store.OperationRecord, server *store.LogicalServer) {
			server.DataGenerationStatus = "unknown"
		}, wantErr: "destroy backup verification requires the exact instance and known current data generation"},
		{name: "incomplete operation", change: func(record *store.OperationRecord, _ *store.LogicalServer) {
			record.Status = protocolstate.OperationRunning
		}, wantErr: "selected operation is not a completed backup of this server and environment"},
		{name: "unsupported backup protocol", change: func(record *store.OperationRecord, _ *store.LogicalServer) {
			record.ProtocolVersion = "0.20.0-draft"
		}, wantErr: "stored backup uses an unsupported protocol version for destroy"},
		{name: "second object crosses the profile", change: addForeignDestroyBackupObject,
			wantErr: "stored backup contains an object outside the server's storage adapter, profile, or environment"},
		{name: "partial backup", change: changeDestroyBackupResult(`"partial":false`, `"partial":true`),
			wantErr: "stored backup result does not carry complete verification for its recorded source"},
		{name: "checksum missing", change: changeDestroyBackupResult(brokerR3Digest([]byte(restoreR3BackupData)), "invalid"),
			wantErr: "stored backup result does not carry complete verification for its recorded source"},
		{name: "game-native backup", change: changeDestroyBackupResult(`"mode":"offline"`, `"mode":"game_native"`),
			wantErr: "stored backup was not captured offline"},
		{name: "foreign storage adapter with same profile", change: changeDestroyBackupResult(restoreR3ObjectRef, strings.Replace(restoreR3ObjectRef, "storage.fake", "storage.other", 1)),
			wantErr: "stored backup contains an object outside the server's storage adapter, profile, or environment"},
		{name: "required version is missing", change: changeDestroyBackupResult(`,"version_id":"v1"`, ""),
			wantErr: "stored backup object lacks an immutable version reference"},
		{name: "versionless object allowed by trusted profile", change: changeDestroyBackupResult(`,"version_id":"v1"`, ""), allowVersionless: true},
		{name: "foreign object profile", change: changeDestroyBackupResult(restoreR3ObjectRef, strings.Replace(restoreR3ObjectRef, "storage-1", "foreign-profile", 1)),
			wantErr: "stored backup contains an object outside the server's storage adapter, profile, or environment"},
		{name: "foreign object environment", change: changeDestroyBackupResult(restoreR3ObjectRef, strings.Replace(restoreR3ObjectRef, "staging", "production", 1)),
			wantErr: "stored backup contains an object outside the server's storage adapter, profile, or environment"},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := restoreR3Server()
			record := storedRestoreBackupRecord("backup-1", schemas.ProtocolVersion(), server)
			record.Status = protocolstate.OperationSucceeded
			record.Result = completedDestroyBackupResult(server)
			if test.change != nil {
				test.change(&record, &server)
			}
			profile := destroyStoredBackupProfile()
			profile.profile.StorageVersioningEnabled = !test.allowVersionless
			resolver, err := NewStoredDestroyBackupResolver(storedRestoreBackupTestOperations{record: record}, schemas, profile)
			if err != nil {
				t.Fatal(err)
			}
			backup, err := resolver.ResolveVerifiedServerBackup(t.Context(), server, server.StorageProfile, record.OperationID)
			assertStoredDestroyEvidence(t, backup, server, err, test.wantErr)
		})
	}
}

func TestDestroyPlansFromStoredBackupAfterReopeningBolt(t *testing.T) {
	fixture := newServerDestroyFixture(t)
	path := filepath.Join(t.TempDir(), "destruction-evidence.db")
	operations, err := store.OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = operations.Close() })
	version := fixture.base.schemas.ProtocolVersion()
	if err := seedStoppedStartTestServer(operations, version); err != nil {
		t.Fatal(err)
	}
	if err := seedKnownDestroyGeneration(operations, version); err != nil {
		t.Fatal(err)
	}
	server, err := operations.GetLogicalServer(startTestEnvID, startTestServerID)
	if err != nil {
		t.Fatal(err)
	}
	seedStoredRestoreBackup(t, operations, version, completedDestroyBackupResult(server.Record))
	operations = reopenRestoreTestStore(t, operations, path)
	profile := destroyStoredBackupProfile()
	resolver, err := NewStoredDestroyBackupResolver(operations, fixture.base.schemas, profile)
	if err != nil {
		t.Fatal(err)
	}
	fixture.workflow.servers, fixture.workflow.backups, fixture.workflow.profiles = operations, resolver, profile
	operation := fixture.operation.Record
	operation.RequestSnapshot.Parameters = json.RawMessage(strings.Replace(string(operation.RequestSnapshot.Parameters), destroyTestBackupID, "backup-1", 1))
	steps, err := fixture.workflow.BuildPlan(t.Context(), operation)
	if err != nil || len(steps) != 4 || steps[2].CapabilityName != "hosting.instance.destroy" {
		t.Fatalf("destroy plan from reopened backup: steps=%d error=%v", len(steps), err)
	}
}

func TestStoredDestroyBackupResolverRequiresExactSelection(t *testing.T) {
	resolver, err := NewStoredDestroyBackupResolver(storedRestoreBackupTestOperations{}, workflowTestSchemas(t), destroyStoredBackupProfile())
	if err != nil {
		t.Fatal(err)
	}
	server := restoreR3Server()
	if _, err := resolver.ResolveVerifiedServerBackup(t.Context(), server, server.StorageProfile, "missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing backup error = %v, want not found", err)
	}
	if _, err := resolver.ResolveVerifiedServerBackup(t.Context(), server, "other-profile", "backup-1"); err == nil ||
		err.Error() != "destroy requires an exact backup ID and the server's storage profile" {
		t.Fatalf("mismatched profile error = %v, want exact scope refusal", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := resolver.ResolveVerifiedServerBackup(ctx, server, server.StorageProfile, "missing"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled backup lookup error = %v, want cancellation", err)
	}
}

func destroyStoredBackupProfile() *staticDestroyProfileResolver {
	return &staticDestroyProfileResolver{profile: ServerDestroyProfile{
		UnitRef: json.RawMessage(startTestUnit), StorageAdapterID: "storage.fake", StorageVersioningEnabled: true,
	}}
}

func completedDestroyBackupResult(server store.LogicalServer) json.RawMessage {
	return json.RawMessage(strings.NewReplacer(
		`"manifest_version":"1"`, `"manifest_version":"2"`,
		`"source_operation_id":"backup-op"`, `"source_operation_id":"backup-1","source_instance_ref":`+string(server.InstanceRef),
		"generation-source", server.DataGenerationID,
		"server-1", server.ServerID,
		"storage-1", server.StorageProfile,
	).Replace(string(restoreR3BackupResult())))
}

func addForeignDestroyBackupObject(record *store.OperationRecord, _ *store.LogicalServer) {
	result := decodeObject(record.Result)
	data := asStringMap(result["operation_data"])
	manifest := asStringMap(data["manifest"])
	objects := asAnySlice(manifest["objects"])
	foreign := decodeObject(mustJSON(objects[0]))
	ref := asStringMap(foreign["object_ref"])
	ref["storage_profile_id"] = "foreign-profile"
	ref["key"] = "server-1/another-object.tar"
	manifest["objects"] = append(objects, foreign)
	record.Result = mustJSON(result)
}

func changeDestroyBackupResult(before, after string) func(*store.OperationRecord, *store.LogicalServer) {
	return func(record *store.OperationRecord, _ *store.LogicalServer) {
		replaceBackupResult(before, after)(record)
	}
}

func assertStoredDestroyEvidence(t *testing.T, backup VerifiedServerBackup, server store.LogicalServer, err error, wantErr string) {
	t.Helper()
	if wantErr != "" {
		if err == nil || err.Error() != wantErr {
			t.Fatalf("backup error = %v, want %s", err, wantErr)
		}
		if backup.IntegrityVerified || backup.BackupID != "" || len(backup.SourceInstanceRef) != 0 {
			t.Fatalf("rejected backup exposed verified evidence: %+v", backup)
		}
		return
	}
	parameters := serverDestroyParameters{VerifiedBackupID: "backup-1", BackupProfile: server.StorageProfile}
	if err != nil || !verifiedBackupBindsServer(backup, server, parameters) || backup.ConsistencyMode != "offline" {
		t.Fatalf("backup = %+v, %v; want verified current offline backup", backup, err)
	}
}
