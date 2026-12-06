package controllerruntime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/workflow"
)

func referenceBackupTestProfile() referenceProfile {
	server := config.ServerProfile{ID: referenceServer, EnvironmentID: referenceEnvironment,
		Adapters: config.ServerAdapters{Hosting: referenceHosting, Storage: referenceStorage, Execution: referenceExecution, Game: referenceGame}}
	server.Lifecycle.Reference = &config.ReferenceLifecycle{Backup: &config.ReferenceBackup{
		ProfileID: referenceBackupProfileID, StorageContainer: "reference-backups", WorldFormat: "paper-world",
		DataSets:         []config.ReferenceBackupDataSet{{DataSetID: referenceBackupDataSet, RelativePaths: []string{"world"}, Required: true, MaximumBytes: 64}},
		ValidationChecks: []config.ReferenceReadinessCheck{{CheckID: referenceBackupCheck, CheckVersion: "1"}},
	}}
	unit := json.RawMessage(`{"adapter_id":"execution.reference","environment_id":"staging","resource_kind":"systemd-unit","external_id":"paper-reference.service"}`)
	provision := workflow.ServerProvisionProfile{GameReleaseID: referenceRelease, UnitRef: unit, ReadinessCheckSetID: referenceReadinessSet,
		RequiredChecks: []workflow.ReadinessRequirement{{CheckID: referenceCheck, CheckVersion: "1"}}}
	backup := referenceBackupProfile(*server.Lifecycle.Reference.Backup, server, provision)
	return referenceProfile{server: server, provision: provision, backup: &backup}
}

func TestReferenceBackupProfileUsesTrustedSettings(t *testing.T) {
	profile := referenceBackupTestProfile()
	backup := *profile.backup
	want := workflow.ServerBackupDataSet{DataSetID: referenceBackupDataSet, RelativePaths: []string{"world"}, Required: true,
		SupportedConsistencyModes: []string{"offline"}, MaximumBytes: 64}
	if len(backup.DataSets) != 1 || !reflect.DeepEqual(backup.DataSets[0], want) {
		t.Fatalf("data sets = %+v", backup.DataSets)
	}
	storage := backup.StorageAdapterID == referenceStorage && backup.StorageProfileID == referenceStorage && backup.StorageContainer == "reference-backups"
	if !storage || backup.ConsistencyMode != "offline" || backup.WorldFormat != "paper-world" {
		t.Fatalf("storage or consistency pins = %+v", backup)
	}
	if backup.GameReleaseID != referenceRelease || !reflect.DeepEqual(backup.UnitRef, profile.provision.UnitRef) ||
		backup.ReadinessCheckSetID != referenceReadinessSet || len(backup.RequiredReadinessChecks) != 1 {
		t.Fatalf("release, unit or readiness pins = %+v", backup)
	}
	if len(backup.ValidationChecks) != 1 || backup.ValidationChecks[0] != (workflow.ReadinessRequirement{CheckID: referenceBackupCheck, CheckVersion: "1"}) {
		t.Fatalf("validation checks = %+v", backup.ValidationChecks)
	}
}

func referenceBackupTestRecord(t *testing.T, profile referenceProfile, server store.LogicalServer) store.OperationRecord {
	t.Helper()
	target := referenceDocument{"adapter_id": referenceStorage, "storage_profile_id": referenceStorage, "environment_id": referenceEnvironment,
		"container": "reference-backups", "key": "reference-paper/backup-1/world"}
	steps := []struct {
		capability string
		input      any
	}{
		{"hosting.instance.inspect", referenceDocument{"instance_ref": server.InstanceRef}},
		{"execution.unit.inspect", referenceDocument{"unit_ref": profile.provision.UnitRef}},
		{"game.data.describe", referenceDocument{"release_id": referenceRelease}},
		{"execution.unit.graceful_stop", referenceDocument{"unit_ref": profile.provision.UnitRef, "grace_period_seconds": 30}},
		{"storage.object.put", referenceDocument{"target": target}},
		{"storage.object.get", referenceDocument{}},
		{"execution.unit.inspect", referenceDocument{"unit_ref": profile.provision.UnitRef}},
	}
	record := store.OperationRecord{OperationType: "server.backup"}
	for _, step := range steps {
		record.Steps = append(record.Steps, store.OperationStep{CapabilityName: step.capability, Input: referenceJSON(t, step.input)})
	}
	return record
}

func TestReferenceBackupRecordedStepsKeepTheirPins(t *testing.T) {
	profile := referenceBackupTestProfile()
	server := store.LogicalServer{ServerID: referenceServer, EnvironmentID: referenceEnvironment, InstanceRef: referenceJSON(t, referenceInstance())}
	if err := profile.checkRecordedBackup(server, referenceBackupTestRecord(t, profile, server)); err != nil {
		t.Fatalf("exact recorded backup was refused: %v", err)
	}
	for _, tc := range []struct {
		name  string
		index int
		input any
		want  string
	}{
		{"repeated unit inspect", 6, referenceDocument{"unit_ref": referenceDocument{"external_id": "other.service"}},
			"recorded execution.unit.inspect input does not match the configured reference deployment"},
		{"release", 2, referenceDocument{"release_id": "other-release"},
			"recorded game.data.describe input does not match the configured reference deployment"},
		{"container", 4, referenceDocument{"target": referenceDocument{"adapter_id": referenceStorage, "storage_profile_id": referenceStorage,
			"environment_id": referenceEnvironment, "container": "elsewhere"}},
			"recorded storage.object.put target does not match the configured backup storage"},
		{"undecodable target", 4, []string{"not", "an", "object"},
			"recorded storage.object.put target does not match the configured backup storage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := referenceBackupTestRecord(t, profile, server)
			record.Steps[tc.index].Input = referenceJSON(t, tc.input)
			if err := profile.checkRecordedBackup(server, record); err == nil || err.Error() != tc.want {
				t.Fatalf("checkRecordedBackup error = %v, want %q", err, tc.want)
			}
		})
	}
	profile.backup = nil
	if err := profile.checkRecordedBackup(server, referenceBackupTestRecord(t, profile, server)); !errors.Is(err, ErrUnsupportedOperation) {
		t.Fatalf("recorded backup without a profile returned %v", err)
	}
}

func TestReferenceBackupAdmissionNeedsABackupProfile(t *testing.T) {
	withBackup := referenceBackupTestProfile()
	withoutBackup := referenceBackupTestProfile()
	withoutBackup.backup = nil
	if !withBackup.supportsOperation("server.backup") || withoutBackup.supportsOperation("server.backup") {
		t.Fatal("server.backup admission does not follow the configured backup profile")
	}
	if !withoutBackup.supportsOperation("server.stop") {
		t.Fatal("a server without a backup profile lost its other reference operations")
	}
	profiles := &referenceProfiles{servers: map[string]referenceProfile{"a": withoutBackup}}
	if profiles.anySupports("server.backup") || !profiles.anySupports("server.start") {
		t.Fatal("controller-wide support does not follow the configured profiles")
	}
	profiles.servers["b"] = withBackup
	if !profiles.anySupports("server.backup") {
		t.Fatal("a configured backup profile was not advertised")
	}
}

func TestReferenceBackupBrokerRequiresValidStaging(t *testing.T) {
	broker, err := newReferenceBackupBroker(config.BackupStaging{}, "controller.yaml")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := broker.IssueStepStreamTransfers(ctx, store.OperationRecord{}, store.OperationStep{}, nil, ""); err == nil ||
		err.Error() != "controller.backup_staging is not configured" {
		t.Fatalf("unconfigured issue error = %v", err)
	}
	if err := broker.VerifyStepStreams(ctx, store.OperationRecord{}, store.OperationStep{}, nil); err == nil ||
		err.Error() != "controller.backup_staging is not configured" {
		t.Fatalf("unconfigured verify error = %v", err)
	}
	invalid := config.BackupStaging{Path: t.TempDir(), MaxStagingBytes: 1, TransferLifetime: "soon", ArtifactLifetime: "1h"}
	if _, err := newReferenceBackupBroker(invalid, "controller.yaml"); err == nil || err.Error() != "controller.backup_staging lifetimes are invalid" {
		t.Fatalf("invalid lifetime error = %v", err)
	}
	refused := config.BackupStaging{Path: t.TempDir(), MaxStagingBytes: 0, TransferLifetime: "1m", ArtifactLifetime: "1h"}
	want := "controller.backup_staging: private staging path, bounded operation bytes, transfer lifetime (1ns..5m), and longer artifact lifetime are required"
	if _, err := newReferenceBackupBroker(refused, "controller.yaml"); err == nil || err.Error() != want {
		t.Fatalf("refused broker error = %v", err)
	}
}

func TestProcessStreamSocketRootMustBeAbsolute(t *testing.T) {
	f := prepareReferenceFixture(t)
	game := f.processAdapterYAML(t, referenceGame, "game", false)
	text := replaceReferenceConfig(t, f.configText(t, false), game, game+"\n      stream_socket_root: relative/streams")
	if err := os.WriteFile(f.configPath, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := config.Load(f.configPath)
	if err == nil || !strings.Contains(err.Error(), "stream_socket_root must be absolute when set") {
		t.Fatalf("Load error = %v", err)
	}
}
