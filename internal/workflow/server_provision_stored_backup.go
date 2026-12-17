package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// ServerProvisionBackupObjects opens immutable backup objects for a provision
// planned without staged readbacks.
type ServerProvisionBackupObjects interface {
	OpenServerProvisionBackupObject(context.Context, store.LogicalServer, string, json.RawMessage) (io.ReadCloser, error)
}

type storedProvisionBackupResolver struct {
	storedBackupRecords
	ServerProvisionBackupObjects
}

// NewStoredProvisionBackupResolver resolves the backup a provision restores
// from the controller's durable operation store. The selected record must be
// a verified backup of this exact logical server and hold the data generation
// the server was destroyed with. server.provision carries no approval, so it
// never rolls a world back; an older backup needs an approved server.restore.
// A backup this server cannot use is reported as ErrLifecycleConflict.
func NewStoredProvisionBackupResolver(operations store.OperationStore, schemas schemaRuntime, objects ServerProvisionBackupObjects) (ServerProvisionBackupResolver, error) {
	if operations == nil || schemas == nil || objects == nil {
		return nil, errors.New("operation store, schema registry and provision backup object source are required")
	}
	return &storedProvisionBackupResolver{storedBackupRecords{operations: operations, schemas: schemas}, objects}, nil
}

func (r *storedProvisionBackupResolver) ResolveServerProvisionBackup(ctx context.Context, server store.LogicalServer, profileID, backupID string) (VerifiedProvisionBackup, error) {
	if ctx == nil || profileID == "" || profileID != server.StorageProfile || backupID == "" {
		return VerifiedProvisionBackup{}, errors.New("provision restore requires an exact backup ID and the server's storage profile")
	}
	record, err := r.loadVerifiedRecord(ctx, server, backupID)
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, errStoredBackupNotSelected) {
		// A missing backup and another server's backup look the same to the caller.
		return VerifiedProvisionBackup{}, lifecycleConflict(errStoredBackupNotSelected.Error())
	}
	if err != nil {
		return VerifiedProvisionBackup{}, err
	}
	if !provisionBackupHoldsLastData(record, server) {
		return VerifiedProvisionBackup{}, lifecycleConflict("the selected backup does not hold the destroyed server's last data generation")
	}
	return VerifiedProvisionBackup{Result: append(json.RawMessage(nil), record.Result...), IntegrityVerified: true}, nil
}

// provisionBackupHoldsLastData requires the backup's generation to be the
// server's last known one, captured with no start after it.
func provisionBackupHoldsLastData(record store.OperationRecord, server store.LogicalServer) bool {
	var result provisionBackupResult
	if json.Unmarshal(record.Result, &result) != nil || server.DataGenerationStatus != "known" || server.DataGenerationID == "" {
		return false
	}
	return result.OperationData.DataGeneration == server.DataGenerationID &&
		backupFollowsLastStart(server.LifecycleEvents, record.OperationID) == nil
}
