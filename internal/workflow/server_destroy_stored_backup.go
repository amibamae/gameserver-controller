package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/amibamae/gameserver-controller/internal/store"
)

type storedDestroyBackupResolver struct {
	storedBackupRecords
	profiles ServerDestroyProfileResolver
}

// NewStoredDestroyBackupResolver reads completed backup evidence from the
// controller's durable store. It does not contact the storage adapter or
// authorize destructive work.
func NewStoredDestroyBackupResolver(operations store.OperationStore, schemas schemaRuntime, profiles ServerDestroyProfileResolver) (ServerDestroyBackupResolver, error) {
	if operations == nil || schemas == nil || profiles == nil {
		return nil, errors.New("operation store, schema registry and trusted destroy profile are required for backup verification")
	}
	return &storedDestroyBackupResolver{storedBackupRecords: storedBackupRecords{operations: operations, schemas: schemas}, profiles: profiles}, nil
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
	return r.verifyBackupStorage(ctx, record, server)
}

func (r *storedDestroyBackupResolver) verifyBackupStorage(ctx context.Context, record store.OperationRecord, server store.LogicalServer) (VerifiedServerBackup, error) {
	profile, err := r.profiles.ResolveServerDestroy(ctx, server)
	if err != nil {
		return VerifiedServerBackup{}, fmt.Errorf("resolve trusted destroy backup storage: %w", err)
	}
	if profile.StorageAdapterID == "" {
		return VerifiedServerBackup{}, errors.New("trusted destroy profile must pin the storage adapter")
	}
	return destroyBackupFromRecord(record, server, profile)
}

type destroyBackupEvidence struct {
	OperationData struct {
		DataGenerationID string                `json:"data_generation_id"`
		Manifest         destroyBackupManifest `json:"manifest"`
	} `json:"operation_data"`
}

type destroyBackupManifest struct {
	Consistency struct {
		Mode string `json:"mode"`
	} `json:"consistency"`
	Objects []struct {
		ObjectRef struct {
			AdapterID     string `json:"adapter_id"`
			ProfileID     string `json:"storage_profile_id"`
			EnvironmentID string `json:"environment_id"`
			VersionID     string `json:"version_id"`
		} `json:"object_ref"`
	} `json:"objects"`
}

func destroyBackupFromRecord(record store.OperationRecord, server store.LogicalServer, profile ServerDestroyProfile) (VerifiedServerBackup, error) {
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
	if err := data.Manifest.validateStorage(server, profile); err != nil {
		return VerifiedServerBackup{}, err
	}
	return VerifiedServerBackup{
		BackupID: record.OperationID, ServerID: server.ServerID, EnvironmentID: server.EnvironmentID,
		StorageProfile: server.StorageProfile, DataGenerationID: data.DataGenerationID, SourceInstanceRef: append(json.RawMessage(nil), source...),
		IntegrityVerified: true, ConsistencyMode: data.Manifest.Consistency.Mode,
	}, nil
}

func (m destroyBackupManifest) validateStorage(server store.LogicalServer, profile ServerDestroyProfile) error {
	for _, object := range m.Objects {
		ref := object.ObjectRef
		if ref.AdapterID != profile.StorageAdapterID || ref.ProfileID != server.StorageProfile || ref.EnvironmentID != server.EnvironmentID {
			return errors.New("stored backup contains an object outside the server's storage adapter, profile, or environment")
		}
		if profile.StorageVersioningEnabled && ref.VersionID == "" {
			return errors.New("stored backup object lacks an immutable version reference")
		}
	}
	return nil
}
