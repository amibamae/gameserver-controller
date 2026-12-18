package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/amibamae/gameserver-controller/internal/backupmanifest"
	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/controllerruntime"
	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
)

// The protocol schema validates the whole result. Decode only the fields needed
// to bind a separately pinned result to the intended offline rehearsal.
type rehearsalBackup struct {
	Partial    bool              `json:"partial"`
	Failed     []json.RawMessage `json:"failed_steps"`
	Unresolved []json.RawMessage `json:"unresolved_conditions"`
	Data       struct {
		ID          string            `json:"backup_id"`
		Environment string            `json:"environment_id"`
		Generation  string            `json:"data_generation_id"`
		State       string            `json:"final_lifecycle_state"`
		Manifest    rehearsalManifest `json:"manifest"`
	} `json:"operation_data"`
}

type rehearsalManifest struct {
	ID          string `json:"backup_id"`
	Source      string `json:"source_operation_id"`
	Server      string `json:"server_id"`
	Environment string `json:"environment_id"`
	Generation  string `json:"data_generation_id"`
	Instance    struct {
		Environment string `json:"environment_id"`
	} `json:"source_instance_ref"`
	Game struct {
		Adapter string `json:"adapter_id"`
	} `json:"game"`
	Consistency struct {
		Mode string `json:"mode"`
	} `json:"consistency"`
	Objects []struct {
		Ref       backupmanifest.ObjectReference `json:"object_ref"`
		SizeBytes int64                          `json:"size_bytes"`
	} `json:"objects"`
}

func checkRehearsal(value config.Config, path, backupID, generation, digest string) error {
	server, err := rehearsalServer(value)
	if err != nil {
		return err
	}
	maxObjectBytes, err := rehearsalStorageLimit(value.Adapters, server)
	if err != nil {
		return err
	}
	backup, err := readPinnedBackup(path, digest)
	if err != nil {
		return err
	}
	if !backup.completeOffline() {
		return errors.New("rehearsal requires a complete offline backup ending in stopped")
	}
	if err := backup.checkSelection(server, backupID, generation); err != nil {
		return err
	}
	return backup.Data.Manifest.checkReadbackBudget(maxObjectBytes, value.Controller.BackupStaging.MaxStagingBytes)
}

// Readbacks run in manifest order. Completed objects occupy their actual size,
// but each new stream needs a reservation of at least one byte, even if empty.
func (m rehearsalManifest) checkReadbackBudget(maxObjectBytes, remaining int64) error {
	for _, object := range m.Objects {
		if object.SizeBytes > maxObjectBytes {
			return errors.New("backup object exceeds Wasabi max_object_bytes")
		}
		if max(object.SizeBytes, 1) > remaining {
			return errors.New("backup readbacks exceed max_staging_bytes")
		}
		remaining -= object.SizeBytes
	}
	return nil
}

func (backup rehearsalBackup) completeOffline() bool {
	if backup.Partial || len(backup.Failed) != 0 || len(backup.Unresolved) != 0 {
		return false
	}
	return backup.Data.State == "stopped" && backup.Data.Manifest.Consistency.Mode == "offline"
}

func (backup rehearsalBackup) checkSelection(server config.ServerProfile, backupID, generation string) error {
	data := backup.Data
	manifest := data.Manifest
	if data.Environment != server.EnvironmentID {
		return errors.New("backup result must belong to the staging environment")
	}
	if data.ID != backupID || manifest.ID != backupID || manifest.Source != backupID {
		return errors.New("backup result and manifest must match the selected operation ID")
	}
	if data.Generation != generation || manifest.Generation != generation {
		return errors.New("backup must match the selected data generation")
	}
	return manifest.checkTarget(server)
}

func rehearsalServer(value config.Config) (config.ServerProfile, error) {
	if len(value.Servers) != 1 {
		return config.ServerProfile{}, errors.New("rehearsal requires exactly one staging server")
	}
	server := value.Servers[0]
	return server, checkRehearsalTarget(value, server)
}

func checkRehearsalTarget(value config.Config, server config.ServerProfile) error {
	staging := slices.ContainsFunc(value.Environments, func(env config.Environment) bool {
		return env.ID == server.EnvironmentID && env.Classification == "staging" && env.ProductionBackupAccess == "none"
	})
	if !staging {
		return errors.New("rehearsal requires a staging target without production backup access")
	}
	ref := server.Lifecycle.Reference
	if ref == nil || ref.Provider != "vultr" || ref.Backup == nil || ref.Restore == nil {
		return errors.New("rehearsal requires a Vultr reference profile with backup and restore")
	}
	return checkRehearsalLimits(ref, server.Lifecycle.IdleShutdown, value.Controller.BackupStaging)
}

func checkRehearsalLimits(ref *config.ReferenceLifecycle, idle string, staging config.BackupStaging) error {
	if ref.CapacityLimit != 1 || ref.CapacityGroupLimit != 1 {
		return errors.New("rehearsal requires capacity_limit and capacity_group_limit of one")
	}
	if ref.AllowDestroy || idle != "" {
		return errors.New("disable destroy and idle shutdown for rehearsal")
	}
	_, lifetime, err := staging.Lifetimes()
	if err != nil || lifetime < 10*time.Minute {
		return errors.New("rehearsal requires at least ten minutes of backup staging lifetime")
	}
	return nil
}

func rehearsalStorageLimit(adapters []config.AdapterProfile, server config.ServerProfile) (int64, error) {
	for _, profile := range adapters {
		if profile.ID != server.Adapters.Storage {
			continue
		}
		settings, ok := config.SettingsOf[*controllerruntime.WasabiSettings](profile)
		if ok && settings.RequireVersionIDs && settings.KeyPrefix == server.ID+"/" {
			return settings.MaxObjectBytes, nil
		}
	}
	return 0, errors.New("rehearsal requires versioned Wasabi storage scoped to the server prefix")
}

func readPinnedBackup(path, digest string) (rehearsalBackup, error) {
	var backup rehearsalBackup
	file, err := os.Open(path)
	if err != nil {
		return backup, err
	}
	defer file.Close()
	const maxBytes = 4 << 20
	raw, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil || len(raw) > maxBytes {
		return backup, errors.New("cannot read backup result within the 4 MiB limit")
	}
	if !strings.EqualFold(backupmanifest.ComputeSHA256(raw), digest) {
		return backup, errors.New("backup result SHA-256 differs from the approved digest")
	}
	schemas, err := schemaregistry.Load()
	if err != nil {
		return backup, err
	}
	schema := "urn:gameserver-controller:" + schemas.ProtocolVersion() + ":operations:server-backup-result"
	if schemas.ValidateJSON(schema, raw) != nil || json.Unmarshal(raw, &backup) != nil {
		return backup, errors.New("invalid server.backup result")
	}
	return backup, nil
}

func (m rehearsalManifest) checkTarget(server config.ServerProfile) error {
	if m.Server != server.ID || m.Game.Adapter != server.Adapters.Game {
		return errors.New("backup manifest must identify the staging server and game")
	}
	if m.Environment != server.EnvironmentID || m.Instance.Environment != server.EnvironmentID {
		return errors.New("backup manifest and source instance must belong to the staging environment")
	}
	return m.checkDataSets(server)
}

func (m rehearsalManifest) checkDataSets(server config.ServerProfile) error {
	backup := server.Lifecycle.Reference.Backup
	prefix := server.ID + "/" + url.PathEscape(m.ID) + "/"
	pending := make(map[string]bool)
	for _, set := range backup.DataSets {
		pending[prefix+url.PathEscape(set.DataSetID)] = set.Required
	}
	for _, object := range m.Objects {
		ref := object.Ref
		if err := checkRehearsalObject(ref, server); err != nil {
			return err
		}
		if _, present := pending[ref.Key]; !present {
			return errors.New("unexpected or repeated object key for the selected backup")
		}
		delete(pending, ref.Key)
	}
	for _, required := range pending {
		if required {
			return errors.New("backup is missing a required data set")
		}
	}
	return nil
}

func checkRehearsalObject(ref backupmanifest.ObjectReference, server config.ServerProfile) error {
	if ref.AdapterID != server.Adapters.Storage || ref.StorageProfile != server.Adapters.Storage || ref.EnvironmentID != server.EnvironmentID {
		return errors.New("backup object must match the staging storage profile and environment")
	}
	if ref.Container != server.Lifecycle.Reference.Backup.StorageContainer {
		return errors.New("backup object must belong to the staging bucket and selected backup")
	}
	if strings.TrimSpace(ref.VersionID) == "" || strings.EqualFold(strings.TrimSpace(ref.VersionID), "null") {
		return errors.New("backup object requires an immutable version ID")
	}
	return nil
}
