package controllerruntime

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/workflow"
)

var referenceRestoreTestRelease = json.RawMessage(`{"game_adapter_id":"game.paper","release_id":"paper-reference-1","game_version":"1.21.4"}`)

// referenceRestoreTestProfile is the backup test profile with release
// metadata bound and a restore block configured but not yet bound.
func referenceRestoreTestProfile() referenceProfile {
	profile := referenceBackupTestProfile()
	profile.provision.GameReleaseDescription = referenceRestoreTestRelease
	profile.backup.GameVersion = "1.21.4"
	profile.server.Lifecycle.Reference.Restore = &config.ReferenceRestore{
		CompatibilityCheckIDs: []string{"paper.world-format"}, RestoreCheckIDs: []string{"paper.level-dat"},
	}
	return profile
}

func referenceGameRuntime(t *testing.T, keep func(adapter.Capability) bool) *Runtime {
	t.Helper()
	runtime := runtimeR6PartialRuntime(t)
	descriptor := referenceDescriptor(referenceGame, runtime.Schemas.ProtocolVersion())
	descriptor.Capabilities = slices.DeleteFunc(descriptor.Capabilities, func(c adapter.Capability) bool { return !keep(c) })
	if err := runtime.Registry.Register(fakeadapter.New(descriptor)); err != nil {
		t.Fatal(err)
	}
	return runtime
}

func TestReferenceRestoreBindsTheConfiguredProfile(t *testing.T) {
	all := func(adapter.Capability) bool { return true }
	profile := referenceRestoreTestProfile()
	value := config.Config{Servers: []config.ServerProfile{profile.server}}
	profile.server.Lifecycle.Reference.Restore = nil
	if err := profile.bindReferenceRestore(referenceGameRuntime(t, all), value); err != nil || profile.restore != nil {
		t.Fatalf("without a restore block: restore %+v, %v", profile.restore, err)
	}
	profile = referenceRestoreTestProfile()
	noRestore := referenceGameRuntime(t, func(c adapter.Capability) bool { return c.Name != "game.restore" })
	const missing = `reference adapter "game.paper" lacks compatible game.restore`
	if err := profile.bindReferenceRestore(noRestore, value); err == nil || err.Error() != missing || profile.restore != nil {
		t.Fatalf("without game.restore: restore %+v, %v; want %q", profile.restore, err, missing)
	}
	if err := profile.bindReferenceRestore(referenceGameRuntime(t, all), value); err != nil {
		t.Fatal(err)
	}
	want := workflow.ServerRestoreProfile{
		ProfileID: referenceBackupProfileID, GameReleaseID: referenceRelease, GameAdapterID: referenceGame, GameVersion: "1.21.4",
		GameReleaseDescription: referenceRestoreTestRelease, RequiredCompatibilityCheckIDs: []string{"paper.world-format"},
		RequiredRestoreCheckIDs: []string{"paper.level-dat"}, StorageProfileID: referenceStorage, StorageAdapterID: referenceStorage,
		UnitRef: profile.provision.UnitRef, ReadinessCheckSetID: referenceReadinessSet, RequiredReadinessChecks: profile.provision.RequiredChecks,
	}
	if profile.restore == nil || !reflect.DeepEqual(*profile.restore, want) {
		t.Fatalf("restore profile = %+v, want %+v", profile.restore, want)
	}
}

// TestReferenceRestoreReadsWithReadScopedWasabiReferences checks that a
// Wasabi binding gives restore only read-scoped references and its version
// requirement.
func TestReferenceRestoreReadsWithReadScopedWasabiReferences(t *testing.T) {
	profile := referenceRestoreTestProfile()
	profile.backupStorage = &referenceBackupStorage{versioned: true, refs: [2]config.SecretReference{
		{SecretRef: "systemd-credential://id", Purpose: "id", PermissionScope: []string{backupStorageRead, backupStorageWrite}},
		{SecretRef: "systemd-credential://key", Purpose: "key", PermissionScope: []string{backupStorageRead, backupStorageWrite}},
	}}
	value := config.Config{Servers: []config.ServerProfile{profile.server}}
	if err := profile.bindReferenceRestore(referenceGameRuntime(t, func(adapter.Capability) bool { return true }), value); err != nil {
		t.Fatal(err)
	}
	want := []adapter.SecretReference{
		{SecretRef: "systemd-credential://id", Purpose: "id", PermissionScope: []string{backupStorageRead}},
		{SecretRef: "systemd-credential://key", Purpose: "key", PermissionScope: []string{backupStorageRead}},
	}
	if !profile.restore.StorageVersioningEnabled || !reflect.DeepEqual(profile.restore.ReadbackSecretRefs, want) {
		t.Fatalf("restore storage = versioned %v, refs %+v; want read-only %+v", profile.restore.StorageVersioningEnabled, profile.restore.ReadbackSecretRefs, want)
	}
}

func referenceRestoreBoundProfile(t *testing.T) referenceProfile {
	t.Helper()
	profile := referenceRestoreTestProfile()
	value := config.Config{Servers: []config.ServerProfile{profile.server}}
	if err := profile.bindReferenceRestore(referenceGameRuntime(t, func(adapter.Capability) bool { return true }), value); err != nil {
		t.Fatal(err)
	}
	return profile
}

// referenceRestoreTestRecord mirrors a restore plan with one staged
// readback and a start after restore.
func referenceRestoreTestRecord(t *testing.T, profile referenceProfile, server store.LogicalServer) store.OperationRecord {
	t.Helper()
	restore := profile.restore
	target := referenceDocument{"server_id": server.ServerID, "environment_id": server.EnvironmentID, "instance_ref": server.InstanceRef}
	object := referenceDocument{"adapter_id": referenceStorage, "storage_profile_id": referenceStorage, "environment_id": referenceEnvironment,
		"container": "reference-backups", "key": "reference-paper/backup-1/world", "version_id": "v1"}
	unit := referenceDocument{"unit_ref": restore.UnitRef}
	readiness := referenceReadinessPin(profile.provision)
	readiness["instance_ref"] = server.InstanceRef
	record := store.OperationRecord{OperationType: "server.restore"}
	for _, step := range []struct {
		capability string
		input      any
	}{
		{"hosting.instance.inspect", referenceDocument{"instance_ref": server.InstanceRef}},
		{"game.compatibility.check", referenceDocument{"source_manifest": referenceDocument{}, "target_release": restore.GameReleaseDescription,
			"required_check_ids": restore.RequiredCompatibilityCheckIDs}},
		{"execution.unit.inspect", unit},
		{"storage.object.get", referenceDocument{"object_ref": object, "expected_size_bytes": 1}},
		{"game.restore", referenceDocument{"target": target, "target_release_id": referenceRelease, "required_check_ids": restore.RequiredRestoreCheckIDs}},
		{"game.restore.inspect", referenceDocument{"backup_id": "backup-1", "target": target}},
		{"execution.unit.start", unit},
		{"execution.unit.inspect", unit},
		{"game.readiness.check", readiness},
	} {
		record.Steps = append(record.Steps, store.OperationStep{CapabilityName: step.capability, Input: referenceJSON(t, step.input)})
	}
	return record
}

func TestReferenceRestoreRecordedStepsKeepTheirPins(t *testing.T) {
	profile := referenceRestoreBoundProfile(t)
	server := store.LogicalServer{ServerID: referenceServer, EnvironmentID: referenceEnvironment, InstanceRef: referenceJSON(t, referenceInstance())}
	if err := profile.checkRecordedRestore(server, referenceRestoreTestRecord(t, profile, server)); err != nil {
		t.Fatalf("exact recorded restore was refused: %v", err)
	}
	otherTarget := referenceDocument{"server_id": referenceServer, "environment_id": referenceEnvironment, "instance_ref": referenceDocument{"external_id": "vm-other"}}
	target := referenceDocument{"server_id": referenceServer, "environment_id": referenceEnvironment, "instance_ref": server.InstanceRef}
	const deployment = " input does not match the configured reference deployment"
	for _, tc := range []struct {
		name       string
		index      int
		capability string
		input      any
		want       string
	}{
		{"other restore target", 4, "", referenceDocument{"target": otherTarget, "target_release_id": referenceRelease,
			"required_check_ids": []string{"paper.level-dat"}}, "recorded game.restore" + deployment},
		{"other restore checks", 4, "", referenceDocument{"target": target, "target_release_id": referenceRelease,
			"required_check_ids": []string{"other"}}, "recorded game.restore" + deployment},
		{"other target release", 1, "", referenceDocument{"target_release": referenceDocument{"release_id": "other"},
			"required_check_ids": []string{"paper.world-format"}}, "recorded game.compatibility.check" + deployment},
		{"readback elsewhere", 3, "", referenceDocument{"object_ref": referenceDocument{"adapter_id": referenceStorage,
			"storage_profile_id": referenceStorage, "environment_id": referenceEnvironment, "container": "elsewhere"}},
			"recorded storage.object.get object does not match the configured backup storage"},
		{"undecodable readback", 3, "", []string{"not", "an", "object"}, "recorded storage.object.get object does not match the configured backup storage"},
		{"other inspected target", 5, "", referenceDocument{"target": otherTarget}, "recorded game.restore.inspect" + deployment},
		{"unpinned capability", 6, "hosting.instance.destroy", referenceDocument{"instance_ref": server.InstanceRef}, "recorded hosting.instance.destroy" + deployment},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := referenceRestoreTestRecord(t, profile, server)
			record.Steps[tc.index].Input = referenceJSON(t, tc.input)
			if tc.capability != "" {
				record.Steps[tc.index].CapabilityName = tc.capability
			}
			if err := profile.checkRecordedRestore(server, record); err == nil || err.Error() != tc.want {
				t.Fatalf("checkRecordedRestore error = %v, want %q", err, tc.want)
			}
		})
	}
	profile.restore = nil
	if err := profile.checkRecordedRestore(server, store.OperationRecord{}); !errors.Is(err, ErrUnsupportedOperation) {
		t.Fatalf("recorded restore without a restore block returned %v", err)
	}
}

func TestReferenceRestoreAdmissionNeedsARestoreBlock(t *testing.T) {
	allowed := referenceRestoreBoundProfile(t)
	refused := referenceBackupTestProfile()
	if !allowed.supportsOperation("server.restore") || refused.supportsOperation("server.restore") {
		t.Fatal("server.restore admission does not follow the restore block")
	}
	profiles := &referenceProfiles{servers: map[string]referenceProfile{"a": refused}}
	if profiles.anySupports("server.restore") {
		t.Fatal("server.restore was advertised without a restore block")
	}
	profiles.servers["b"] = allowed
	if !profiles.anySupports("server.restore") {
		t.Fatal("a server with a restore block was not advertised")
	}
}

func TestReferenceRestoreRefusesUnstagedObjectReads(t *testing.T) {
	_, err := refusedRestoreObjects{}.OpenServerRestoreBackupObject(context.Background(), store.LogicalServer{}, referenceStorage, nil)
	if err == nil || err.Error() != "reference restore reads backup objects only through staged storage readback" {
		t.Fatalf("unstaged object read = %v", err)
	}
}
