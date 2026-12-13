package controllerruntime

import (
	"errors"
	"path/filepath"

	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// StagingAttachmentStatus reports evidence already recorded in the local
// staging store. It does not indicate current guest readiness.
type StagingAttachmentStatus struct {
	StagingAttachmentResult
	ReleaseDescriptionSHA256 string `json:"release_description_sha256"`
}

// ReadStagingAttachmentStatus loads historical evidence for one configured
// staging server without opening its release manifest or any adapter.
func ReadStagingAttachmentStatus(value config.Config, configPath, serverID string) (StagingAttachmentStatus, error) {
	if configPath == "" || serverID == "" {
		return StagingAttachmentStatus{}, errors.New("staging attachment requires a config path and server ID")
	}
	if err := config.Validate(value); err != nil {
		return StagingAttachmentStatus{}, err
	}
	server, err := stagingAttachmentServer(value, serverID)
	if err != nil {
		return StagingAttachmentStatus{}, err
	}
	dbPath, err := filepath.Abs(config.ResolveStateStorePath(configPath, value.Controller.StateStore.Path))
	if err != nil {
		return StagingAttachmentStatus{}, err
	}
	record, err := store.ReadRecordedStagingAttachment(dbPath, server.EnvironmentID, serverID)
	if err != nil {
		return StagingAttachmentStatus{}, err
	}
	return StagingAttachmentStatus{
		StagingAttachmentResult: StagingAttachmentResult{
			Status: "recorded", ServerID: record.ServerID, Environment: record.EnvironmentID,
			Endpoint: record.Endpoint, DatabasePath: dbPath, Node: record.Node,
			VMID: record.VMID, VMName: record.VMName, UnitID: record.UnitID,
			ReleaseID: record.ReleaseID, VerifiedAt: &record.VerifiedAt,
		},
		ReleaseDescriptionSHA256: record.ReleaseDescriptionSHA256,
	}, nil
}
