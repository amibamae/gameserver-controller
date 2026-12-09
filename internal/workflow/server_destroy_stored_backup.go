package workflow

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/amibamae/gameserver-controller/internal/store"
)

type storedDestroyBackupResolver struct {
	storedBackupRecords
}

// NewStoredDestroyBackupResolver reads completed backup evidence from the
// controller's durable store. It does not contact the storage adapter or
// authorize destructive work.
func NewStoredDestroyBackupResolver(operations store.OperationStore, schemas schemaRuntime) (ServerDestroyBackupResolver, error) {
	if operations == nil || schemas == nil {
		return nil, errors.New("operation store and schema registry are required for destroy backup verification")
	}
	return &storedDestroyBackupResolver{storedBackupRecords{operations: operations, schemas: schemas}}, nil
}

func (r *storedDestroyBackupResolver) ResolveVerifiedServerBackup(ctx context.Context, server store.LogicalServer, profileID, backupID string) (VerifiedServerBackup, error) {
	if ctx == nil || profileID == "" || profileID != server.StorageProfile || backupID == "" {
		return VerifiedServerBackup{}, errors.New("destroy requires an exact backup ID and the server's storage profile")
	}
	if server.DataGenerationStatus != "known" || server.DataGenerationID == "" || !isObject(server.InstanceRef) {
		return VerifiedServerBackup{}, errors.New("destroy backup verification requires the exact instance and known current data generation")
	}
	record, err := r.loadVerifiedRecord(ctx, server, backupID)
	if err != nil {
		return VerifiedServerBackup{}, err
	}
	if record.ProtocolVersion != r.schemas.ProtocolVersion() {
		return VerifiedServerBackup{}, errors.New("stored backup uses an unsupported protocol version for destroy")
	}
	return destroyBackupFromRecord(record, server, profileID)
}

type destroyBackupEvidence struct {
	OperationData struct {
		DataGenerationID string `json:"data_generation_id"`
		Manifest         struct {
			Consistency struct {
				Mode string `json:"mode"`
			} `json:"consistency"`
			Objects []struct {
				ObjectRef struct {
					ProfileID     string `json:"storage_profile_id"`
					EnvironmentID string `json:"environment_id"`
				} `json:"object_ref"`
			} `json:"objects"`
		} `json:"manifest"`
	} `json:"operation_data"`
}

func destroyBackupFromRecord(record store.OperationRecord, server store.LogicalServer, profileID string) (VerifiedServerBackup, error) {
	var evidence destroyBackupEvidence
	if err := json.Unmarshal(record.Result, &evidence); err != nil {
		return VerifiedServerBackup{}, errors.New("stored destroy backup evidence is malformed")
	}
	data := evidence.OperationData
	source := storedBackupSourceInstance(record)
	if data.DataGenerationID != server.DataGenerationID || !equalJSON(source, server.InstanceRef) {
		return VerifiedServerBackup{}, errors.New("stored backup does not prove the current generation of the exact instance")
	}
	if data.Manifest.Consistency.Mode != "offline" {
		return VerifiedServerBackup{}, errors.New("stored backup was not captured offline")
	}
	for _, object := range data.Manifest.Objects {
		ref := object.ObjectRef
		if ref.ProfileID != profileID || ref.EnvironmentID != server.EnvironmentID {
			return VerifiedServerBackup{}, errors.New("stored backup contains an object outside the server's storage profile or environment")
		}
	}
	return VerifiedServerBackup{
		BackupID: record.OperationID, ServerID: server.ServerID, EnvironmentID: server.EnvironmentID,
		StorageProfile: profileID, DataGenerationID: data.DataGenerationID, SourceInstanceRef: append(json.RawMessage(nil), source...),
		IntegrityVerified: true, ConsistencyMode: data.Manifest.Consistency.Mode,
	}, nil
}
