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

const provisionOtherGeneration = "the selected backup does not hold the destroyed server's last data generation"

// storedProvisionBackup is a destroyed server and its completed final backup.
func storedProvisionBackup(t *testing.T) (store.LogicalServer, store.OperationRecord) {
	t.Helper()
	server := restoreR3Server()
	server.LifecycleState, server.InstanceRef = protocolstate.ServerDestroyed, nil
	server.DataGenerationID = "generation-source"
	server.LifecycleEvents = backupHistory("backup-1")
	record := storedRestoreBackupRecord("backup-1", workflowTestSchemas(t).ProtocolVersion(), server)
	record.Target.InstanceRef = json.RawMessage(restoreR3Instance)
	result := strings.Replace(string(restoreR3BackupResult()), "\"manifest_version\":\"1\"", "\"manifest_version\":\"2\"", 1)
	result = strings.Replace(result, "\"source_operation_id\":\"backup-op\"",
		"\"source_operation_id\":\"backup-1\",\"source_instance_ref\":"+restoreR3Instance, 1)
	record.Status, record.Result = protocolstate.OperationSucceeded, json.RawMessage(result)
	return server, record
}

func TestStoredProvisionBackupResolverAcceptsOnlyTheLastVerifiedWorld(t *testing.T) {
	const incomplete = "selected operation is not a completed backup of this server and environment"
	for _, test := range []struct {
		name   string
		change func(*store.LogicalServer, *store.OperationRecord)
		want   string
	}{
		{"last verified backup", nil, ""},
		{"another server's backup", func(_ *store.LogicalServer, r *store.OperationRecord) { r.Target.ServerID = "other-server" }, incomplete},
		{"another environment's backup", func(_ *store.LogicalServer, r *store.OperationRecord) { r.Target.EnvironmentID = "production" }, incomplete},
		{"an unfinished backup", func(_ *store.LogicalServer, r *store.OperationRecord) { r.Status = protocolstate.OperationRunning }, incomplete},
		{"another operation", func(_ *store.LogicalServer, r *store.OperationRecord) { r.OperationType = "server.restore" }, incomplete},
		{"an earlier generation", func(s *store.LogicalServer, _ *store.OperationRecord) { s.DataGenerationID = "generation-later" }, provisionOtherGeneration},
		{"an uncertain generation", func(s *store.LogicalServer, _ *store.OperationRecord) { s.DataGenerationStatus = "uncertain" }, provisionOtherGeneration},
		{"no recorded generation", func(s *store.LogicalServer, _ *store.OperationRecord) { s.DataGenerationID = "" }, provisionOtherGeneration},
		{"started after the backup", func(s *store.LogicalServer, _ *store.OperationRecord) {
			s.LifecycleEvents = append(s.LifecycleEvents, startHistory("server.start")...)
		}, provisionOtherGeneration},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, record := storedProvisionBackup(t)
			if test.change != nil {
				test.change(&server, &record)
			}
			resolver, err := NewStoredProvisionBackupResolver(storedRestoreBackupTestOperations{record: record}, workflowTestSchemas(t), &staticProvisionBackupResolver{})
			if err != nil {
				t.Fatal(err)
			}
			verified, err := resolver.ResolveServerProvisionBackup(t.Context(), server, server.StorageProfile, "backup-1")
			assertStoredRestoreBackupLookup(t, verified, err, record.Result, test.want)
			if errors.Is(err, ErrLifecycleConflict) != (test.want != "") {
				t.Fatalf("lookup error = %v, want a lifecycle conflict only for a refused backup", err)
			}
		})
	}
}

type failingBackupOperations struct{ store.OperationStore }

func (failingBackupOperations) GetOperation(string) (store.StoredOperation, error) {
	return store.StoredOperation{}, errors.New("store unavailable")
}

func TestStoredProvisionBackupResolverRequiresExactSelection(t *testing.T) {
	const want = "provision restore requires an exact backup ID and the server's storage profile"
	server, record := storedProvisionBackup(t)
	resolver, err := NewStoredProvisionBackupResolver(storedRestoreBackupTestOperations{record: record}, workflowTestSchemas(t), &staticProvisionBackupResolver{})
	if err != nil {
		t.Fatal(err)
	}
	for _, selection := range [][2]string{{"another-profile", "backup-1"}, {"", "backup-1"}, {server.StorageProfile, ""}} {
		if _, err := resolver.ResolveServerProvisionBackup(t.Context(), server, selection[0], selection[1]); provisionErrText(err) != want {
			t.Fatalf("selection %q = %v, want %q", selection, err, want)
		}
	}
	if _, err := resolver.ResolveServerProvisionBackup(t.Context(), server, server.StorageProfile, "missing"); !errors.Is(err, ErrLifecycleConflict) ||
		provisionErrText(err) != "selected operation is not a completed backup of this server and environment" {
		t.Fatalf("missing backup = %v, want the same refusal as another server's backup", err)
	}
	unreadable, err := NewStoredProvisionBackupResolver(failingBackupOperations{}, workflowTestSchemas(t), &staticProvisionBackupResolver{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := unreadable.ResolveServerProvisionBackup(t.Context(), server, server.StorageProfile, "backup-1"); provisionErrText(err) != "store unavailable" || errors.Is(err, ErrLifecycleConflict) {
		t.Fatalf("unreadable store = %v, want the store failure and no refusal", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := resolver.ResolveServerProvisionBackup(ctx, server, server.StorageProfile, "backup-1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled lookup = %v, want cancellation", err)
	}
	if _, err := NewStoredProvisionBackupResolver(nil, nil, nil); provisionErrText(err) != "operation store, schema registry and provision backup object source are required" {
		t.Fatalf("incomplete resolver = %v", err)
	}
}
