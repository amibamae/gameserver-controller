package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// ServerRestoreBackupObjects opens immutable backup objects for the restore
// transport. The restore workflow checks the object order, size and checksum.
type ServerRestoreBackupObjects interface {
	OpenServerRestoreBackupObject(context.Context, store.LogicalServer, string, json.RawMessage) (io.ReadCloser, error)
}

// errStoredBackupNotSelected refuses an operation that is not a finished
// backup of the requested server.
var errStoredBackupNotSelected = errors.New("selected operation is not a completed backup of this server and environment")

type storedBackupRecords struct {
	operations store.OperationStore
	schemas    schemaRuntime
}

type storedRestoreBackupResolver struct {
	storedBackupRecords
	ServerRestoreBackupObjects
}

// NewStoredRestoreBackupResolver resolves backup metadata from the same durable
// operation store as the controller. Object bytes come from the configured
// source. A selected record must be a complete backup of this logical server.
func NewStoredRestoreBackupResolver(operations store.OperationStore, schemas schemaRuntime, objects ServerRestoreBackupObjects) (ServerRestoreBackupResolver, error) {
	if operations == nil || schemas == nil || objects == nil {
		return nil, errors.New("operation store, schema registry and restore backup object source are required")
	}
	return &storedRestoreBackupResolver{storedBackupRecords{operations: operations, schemas: schemas}, objects}, nil
}

func (r *storedRestoreBackupResolver) ResolveServerRestoreBackup(ctx context.Context, server store.LogicalServer, profileID, backupID string) (VerifiedProvisionBackup, error) {
	if ctx == nil || profileID == "" || profileID != server.StorageProfile || backupID == "" {
		return VerifiedProvisionBackup{}, errors.New("restore requires an exact backup ID and the server's storage profile")
	}
	record, err := r.loadVerifiedRecord(ctx, server, backupID)
	if err != nil {
		return VerifiedProvisionBackup{}, err
	}
	return VerifiedProvisionBackup{Result: append(json.RawMessage(nil), record.Result...), IntegrityVerified: true}, nil
}

func (r storedBackupRecords) loadVerifiedRecord(ctx context.Context, server store.LogicalServer, backupID string) (store.OperationRecord, error) {
	if err := ctx.Err(); err != nil {
		return store.OperationRecord{}, err
	}
	stored, err := r.operations.GetOperation(backupID)
	if err != nil {
		return store.OperationRecord{}, err
	}
	record := stored.Record
	if !storedBackupMatchesTarget(record, server, backupID) {
		return store.OperationRecord{}, errStoredBackupNotSelected
	}
	schema := "urn:gameserver-controller:" + r.schemas.ProtocolVersion() + ":operations:server-backup-result"
	if r.schemas.ValidateJSON(schema, record.Result) != nil || !storedBackupBindsManifest(record) {
		return store.OperationRecord{}, errors.New("stored backup result does not carry complete verification for its recorded source")
	}
	return record, nil
}

func storedBackupMatchesTarget(record store.OperationRecord, server store.LogicalServer, backupID string) bool {
	if record.OperationType != "server.backup" || record.Status != protocolstate.OperationSucceeded || record.OperationID != backupID {
		return false
	}
	return record.Target.ServerID == server.ServerID && record.Target.EnvironmentID == server.EnvironmentID
}

func storedBackupBindsManifest(record store.OperationRecord) bool {
	var result provisionBackupResult
	if json.Unmarshal(record.Result, &result) != nil || result.Partial || len(result.FailedSteps) != 0 || len(result.UnresolvedConditions) != 0 {
		return false
	}
	data := result.OperationData
	if data.BackupID != record.OperationID || data.EnvironmentID != record.Target.EnvironmentID || data.DataGeneration == "" {
		return false
	}
	source := storedBackupSourceInstance(record)
	binding := backupResultData{DataGenerationID: data.DataGeneration, Manifest: data.Manifest}
	return isObject(source) && backupResultManifestBound(binding, record, store.LogicalServer{InstanceRef: source})
}

func storedBackupSourceInstance(record store.OperationRecord) json.RawMessage {
	if len(record.Target.InstanceRef) != 0 {
		return record.Target.InstanceRef
	}
	inspection := operationStep(record, backupInspectInstanceStep)
	if inspection.CapabilityName != "hosting.instance.inspect" || inspection.Status != protocolstate.StepSucceeded {
		return nil
	}
	return stepField(inspection.Input, "instance_ref")
}
