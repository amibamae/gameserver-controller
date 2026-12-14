package controllerruntime

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const (
	provisionOverridesRefused = "reference provision supports only a fresh host without request-specific backup, network, firewall, SSH, secret or label overrides"
	provisionRestoreNotOpted  = "the recorded plan restores a backup, which this reference profile does not allow"
)

// provisionRestoreBoundProfile binds the restore test profile with versioned
// storage, opted in to provisioning from a backup or not.
func provisionRestoreBoundProfile(t *testing.T, optedIn bool) referenceProfile {
	t.Helper()
	profile := referenceRestoreTestProfile()
	profile.server.Lifecycle.Reference.Restore.ProvisionFromBackup = optedIn
	profile.backupStorage = &referenceBackupStorage{versioned: true, refs: [2]config.SecretReference{
		{SecretRef: "systemd-credential://id", Purpose: "id", PermissionScope: []string{backupStorageRead, backupStorageWrite}},
		{SecretRef: "systemd-credential://key", Purpose: "key", PermissionScope: []string{backupStorageRead, backupStorageWrite}},
	}}
	value := config.Config{Servers: []config.ServerProfile{profile.server}}
	if err := profile.bindReferenceRestore(referenceGameRuntime(t, func(adapter.Capability) bool { return true }), value); err != nil {
		t.Fatal(err)
	}
	return profile
}

func TestProvisionRestoreBindsOnlyWhenOptedIn(t *testing.T) {
	plain := provisionRestoreBoundProfile(t, false)
	if plain.provisionsFromBackup() || plain.provision.BackupStorageProfileID != "" || plain.provision.ReadbackSecretRefs != nil {
		t.Fatalf("provision without the option was bound to backup storage: %+v", plain.provision)
	}
	opted := provisionRestoreBoundProfile(t, true)
	got, restore := opted.provision, opted.restore
	if !opted.provisionsFromBackup() || got.BackupStorageProfileID != referenceStorage || got.BackupStorageAdapterID != referenceStorage || !got.BackupStorageVersioningEnabled {
		t.Fatalf("provision storage = %q through %q, versioned %v", got.BackupStorageProfileID, got.BackupStorageAdapterID, got.BackupStorageVersioningEnabled)
	}
	if !slices.Equal(got.RequiredCompatibilityCheckIDs, []string{"paper.world-format"}) || !slices.Equal(got.RequiredRestoreCheckIDs, []string{"paper.level-dat"}) {
		t.Fatalf("provision checks = %v, %v", got.RequiredCompatibilityCheckIDs, got.RequiredRestoreCheckIDs)
	}
	if len(got.ReadbackSecretRefs) != 2 || !reflect.DeepEqual(got.ReadbackSecretRefs, restore.ReadbackSecretRefs) ||
		!slices.Equal(got.ReadbackSecretRefs[0].PermissionScope, []string{backupStorageRead}) {
		t.Fatalf("provision readback references = %+v, want the read-only restore references", got.ReadbackSecretRefs)
	}
}

func TestProvisionSelectionAllowsABackupOnlyWhenOptedIn(t *testing.T) {
	for _, tc := range []struct {
		name    string
		optedIn bool
		change  func(referenceDocument)
		want    string
	}{
		{"backup without the option", false, func(r referenceDocument) { r["restore_backup_id"] = "backup-1" }, provisionOverridesRefused},
		{"backup with the option", true, func(r referenceDocument) { r["restore_backup_id"] = "backup-1" }, ""},
		{"no backup with the option", true, func(referenceDocument) {}, ""},
		{"network override with the option", true, func(r referenceDocument) {
			r["restore_backup_id"], r["network_profile"] = "backup-1", "private"
		}, provisionOverridesRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profile := provisionRestoreBoundProfile(t, tc.optedIn)
			request := referenceProvisionRequest()
			request["hosting_adapter_id"] = profile.server.Adapters.Hosting
			tc.change(request)
			got := ""
			if err := profile.checkProvisionSelection(referenceJSON(t, request)); err != nil {
				got = err.Error()
			}
			if got != tc.want {
				t.Fatalf("selection = %q, want %q", got, tc.want)
			}
		})
	}
}

// provisionRestoreTestRecord mirrors a provision plan that restores a backup
// of two objects.
func provisionRestoreTestRecord(t *testing.T, profile referenceProfile) store.OperationRecord {
	t.Helper()
	provision := profile.provision
	object := func(key string) any {
		return referenceDocument{"object_ref": referenceDocument{"adapter_id": referenceStorage, "storage_profile_id": referenceStorage,
			"environment_id": referenceEnvironment, "container": "reference-backups", "key": key, "version_id": "v1"}}
	}
	record := store.OperationRecord{OperationType: "server.provision"}
	add := func(capability string, input any) {
		record.Steps = append(record.Steps, store.OperationStep{CapabilityName: capability, Input: referenceJSON(t, input)})
	}
	add("game.compatibility.check", referenceDocument{"target_release": referenceRestoreTestRelease, "required_check_ids": []string{"paper.world-format"}})
	add("storage.object.get", object("world"))
	add("storage.object.get", object("nether"))
	add("game.restore", referenceDocument{"target_release_id": referenceRelease, "required_check_ids": []string{"paper.level-dat"}})
	for _, pin := range referenceProvisionPins(provision) {
		add(pin.capability, pin.fields)
	}
	return record
}

func TestRecordedProvisionRestoreKeepsItsPins(t *testing.T) {
	const deployment = " input does not match the configured reference deployment"
	const otherStorage = "recorded storage.object.get object does not match the configured backup storage"
	for _, tc := range []struct {
		name    string
		optedIn bool
		change  func(*store.OperationRecord)
		want    string
	}{
		{"exact plan with two objects", true, nil, ""},
		{"option turned off", false, nil, provisionRestoreNotOpted},
		{"option turned off, readback only", false, func(r *store.OperationRecord) { r.Steps = slices.Delete(r.Steps, 3, 4) }, provisionRestoreNotOpted},
		{"option turned off, restore only", false, func(r *store.OperationRecord) { r.Steps = slices.Delete(r.Steps, 1, 3) }, provisionRestoreNotOpted},
		{"plain provision without the option", false, func(r *store.OperationRecord) { r.Steps = r.Steps[4:] }, ""},
		{"other target release", true, func(r *store.OperationRecord) {
			r.Steps[0].Input = json.RawMessage(`{"target_release":{"release_id":"other"},"required_check_ids":["paper.world-format"]}`)
		}, "recorded game.compatibility.check" + deployment},
		{"other restore checks", true, func(r *store.OperationRecord) {
			r.Steps[3].Input = json.RawMessage(`{"target_release_id":"` + referenceRelease + `","required_check_ids":["other"]}`)
		}, "recorded game.restore" + deployment},
		{"second object elsewhere", true, func(r *store.OperationRecord) {
			r.Steps[2].Input = json.RawMessage(`{"object_ref":{"adapter_id":"storage.other"}}`)
		}, otherStorage},
		{"repeated restore", true, func(r *store.OperationRecord) { r.Steps = append(r.Steps, r.Steps[3]) },
			"the recorded reference plan contains a duplicate capability"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profile := provisionRestoreBoundProfile(t, tc.optedIn)
			record := provisionRestoreTestRecord(t, profile)
			if tc.change != nil {
				tc.change(&record)
			}
			got := ""
			if err := profile.checkRecordedProvisionSteps(record); err != nil {
				got = err.Error()
			}
			if got != tc.want {
				t.Fatalf("recorded plan = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestOnlyStepsBeforeTheFirstCreateMayLackCapacity pins which recorded steps
// may run with no capacity reservation.
func TestOnlyStepsBeforeTheFirstCreateMayLackCapacity(t *testing.T) {
	for _, tc := range []struct {
		capability string
		attempt    int
		want       bool
	}{
		{"hosting.instance.create", 0, true},
		{"hosting.instance.create", 1, false},
		{"game.compatibility.check", 0, true},
		{"game.compatibility.check", 1, false},
		{"storage.object.get", 0, true},
		{"storage.object.get", 1, false},
		{"hosting.instance.wait", 0, false},
		{"game.restore", 0, false},
	} {
		create := store.OperationStep{CapabilityName: "hosting.instance.create", Attempt: tc.attempt}
		step := store.OperationStep{CapabilityName: tc.capability}
		if tc.capability == create.CapabilityName {
			step = create
		}
		record := store.OperationRecord{Steps: []store.OperationStep{create, step}}
		if got := referenceStepPrecedesCreate(record, step); got != tc.want {
			t.Errorf("%s with create attempt %d precedes the create = %v, want %v", tc.capability, tc.attempt, got, tc.want)
		}
	}
}

func TestReferenceProvisionRefusesUnstagedObjectReads(t *testing.T) {
	_, err := refusedRestoreObjects{}.OpenServerProvisionBackupObject(context.Background(), store.LogicalServer{}, referenceStorage, nil)
	if err == nil || err.Error() != "reference restore reads backup objects only through staged storage readback" {
		t.Fatalf("unstaged object read = %v", err)
	}
}

// TestDeploymentEvidenceAllowsSeveralBackupObjects keeps a server restored
// from a multi-object backup usable for later operations, with the option on
// or off, while its unit must still match.
func TestDeploymentEvidenceAllowsSeveralBackupObjects(t *testing.T) {
	for _, optedIn := range []bool{true, false} {
		profile := provisionRestoreBoundProfile(t, optedIn)
		var unit referenceResource
		if err := json.Unmarshal(profile.provision.UnitRef, &unit); err != nil {
			t.Fatal(err)
		}
		profile.unit = unit
		instance := referenceInstance()
		server := store.LogicalServer{ServerID: referenceServer, EnvironmentID: referenceEnvironment, InstanceRef: referenceJSON(t, instance)}
		operation := provisionRestoreTestRecord(t, profile)
		operation.Status = protocolstate.OperationSucceeded
		operation.Target = store.OperationTarget{ServerID: referenceServer, EnvironmentID: referenceEnvironment}
		operation.Result = referenceJSON(t, referenceDocument{"operation_data": referenceDocument{"instance_ref": instance,
			"game":      referenceDocument{"adapter_id": referenceGame, "release_ref": referenceRelease},
			"execution": referenceDocument{"adapter_id": profile.server.Adapters.Execution, "unit_ref": unit}}})
		if err := profile.checkDeployment(server, operation); err != nil {
			t.Fatalf("restored deployment with the option %v = %v", optedIn, err)
		}
		operation.Steps = slices.DeleteFunc(operation.Steps, func(step store.OperationStep) bool { return step.CapabilityName == "execution.unit.create" })
		want := "recorded execution.unit.create input does not match the configured reference deployment"
		if err := profile.checkDeployment(server, operation); err == nil || err.Error() != want {
			t.Fatalf("deployment without its unit = %v, want %q", err, want)
		}
	}
}
