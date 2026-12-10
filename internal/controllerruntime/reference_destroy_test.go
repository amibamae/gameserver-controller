package controllerruntime

import (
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

func referenceDestroyTestProfile() referenceProfile {
	profile := referenceBackupTestProfile()
	profile.server.Lifecycle.Reference.AllowDestroy = true
	profile.destroy = &workflow.ServerDestroyProfile{UnitRef: profile.provision.UnitRef, StorageAdapterID: referenceStorage}
	return profile
}

// referenceDestroyTestRecord mirrors the destroy plan: inspect the instance
// and the unit, destroy the instance, then inspect it again.
func referenceDestroyTestRecord(t *testing.T, profile referenceProfile, server store.LogicalServer) store.OperationRecord {
	t.Helper()
	instance := referenceDocument{"instance_ref": server.InstanceRef}
	record := store.OperationRecord{OperationType: "server.destroy"}
	for _, step := range []struct {
		capability string
		input      any
	}{
		{"hosting.instance.inspect", instance},
		{"execution.unit.inspect", referenceDocument{"unit_ref": profile.provision.UnitRef}},
		{"hosting.instance.destroy", instance},
		{"hosting.instance.inspect", instance},
	} {
		record.Steps = append(record.Steps, store.OperationStep{CapabilityName: step.capability, Input: referenceJSON(t, step.input)})
	}
	return record
}

func TestReferenceDestroyRecordedStepsKeepTheirPins(t *testing.T) {
	profile := referenceDestroyTestProfile()
	server := store.LogicalServer{ServerID: referenceServer, EnvironmentID: referenceEnvironment, InstanceRef: referenceJSON(t, referenceInstance())}
	if err := profile.checkRecordedDestroy(server, referenceDestroyTestRecord(t, profile, server)); err != nil {
		t.Fatalf("exact recorded destroy was refused: %v", err)
	}
	other := referenceDocument{"instance_ref": referenceDocument{"adapter_id": referenceHosting, "environment_id": referenceEnvironment,
		"resource_kind": "instance", "external_id": "vm-other"}}
	for _, tc := range []struct {
		name       string
		index      int
		capability string
		input      any
		want       string
	}{
		{"other instance destroyed", 2, "", other, "recorded hosting.instance.destroy input does not match the configured reference deployment"},
		{"other instance verified", 3, "", other, "recorded hosting.instance.inspect input does not match the configured reference deployment"},
		{"other unit", 1, "", referenceDocument{"unit_ref": referenceDocument{"external_id": "other.service"}},
			"recorded execution.unit.inspect input does not match the configured reference deployment"},
		{"unpinned capability", 3, "execution.unit.start", referenceDocument{"unit_ref": profile.provision.UnitRef},
			"recorded execution.unit.start input does not match the configured reference deployment"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := referenceDestroyTestRecord(t, profile, server)
			record.Steps[tc.index].Input = referenceJSON(t, tc.input)
			if tc.capability != "" {
				record.Steps[tc.index].CapabilityName = tc.capability
			}
			if err := profile.checkRecordedDestroy(server, record); err == nil || err.Error() != tc.want {
				t.Fatalf("checkRecordedDestroy error = %v, want %q", err, tc.want)
			}
		})
	}
	profile.destroy = nil
	if err := profile.checkRecordedDestroy(server, referenceDestroyTestRecord(t, profile, server)); !errors.Is(err, ErrUnsupportedOperation) {
		t.Fatalf("recorded destroy without allow_destroy returned %v", err)
	}
}

func TestReferenceDestroyAdmissionNeedsAllowDestroy(t *testing.T) {
	allowed := referenceDestroyTestProfile()
	refused := referenceBackupTestProfile()
	if !allowed.supportsOperation("server.destroy") || refused.supportsOperation("server.destroy") {
		t.Fatal("server.destroy admission does not follow allow_destroy")
	}
	if !refused.supportsOperation("server.backup") || !refused.supportsOperation("server.stop") {
		t.Fatal("a server without allow_destroy lost its other reference operations")
	}
	profiles := &referenceProfiles{servers: map[string]referenceProfile{"a": refused}}
	if profiles.anySupports("server.destroy") {
		t.Fatal("server.destroy was advertised without allow_destroy")
	}
	profiles.servers["b"] = allowed
	if !profiles.anySupports("server.destroy") {
		t.Fatal("a server with allow_destroy was not advertised")
	}
}

// TestReferenceDestroyBindsTheConfiguredProfile checks the destroy profile
// built at startup, and that it needs the hosting destroy capability.
func TestReferenceDestroyBindsTheConfiguredProfile(t *testing.T) {
	hosting := func(t *testing.T, keep func(adapter.Capability) bool) *Runtime {
		t.Helper()
		runtime := runtimeR6PartialRuntime(t)
		descriptor := referenceDescriptor(referenceHosting, runtime.Schemas.ProtocolVersion())
		descriptor.Capabilities = slices.DeleteFunc(descriptor.Capabilities, func(c adapter.Capability) bool { return !keep(c) })
		if err := runtime.Registry.Register(fakeadapter.New(descriptor)); err != nil {
			t.Fatal(err)
		}
		return runtime
	}
	all := func(adapter.Capability) bool { return true }
	profile := referenceBackupTestProfile()
	value := config.Config{Servers: []config.ServerProfile{profile.server}}
	if err := profile.bindReferenceDestroy(hosting(t, all), value); err != nil || profile.destroy != nil {
		t.Fatalf("without allow_destroy: destroy %+v, %v", profile.destroy, err)
	}
	profile.server.Lifecycle.Reference.AllowDestroy = true
	noDestroy := hosting(t, func(c adapter.Capability) bool { return c.Name != "hosting.instance.destroy" })
	const missing = `reference adapter "hosting.reference" lacks compatible hosting.instance.destroy`
	if err := profile.bindReferenceDestroy(noDestroy, value); err == nil || err.Error() != missing || profile.destroy != nil {
		t.Fatalf("without the destroy capability: destroy %+v, %v; want %q", profile.destroy, err, missing)
	}
	if err := profile.bindReferenceDestroy(hosting(t, all), value); err != nil {
		t.Fatal(err)
	}
	want := workflow.ServerDestroyProfile{UnitRef: profile.provision.UnitRef, StorageAdapterID: referenceStorage}
	if profile.destroy == nil || !reflect.DeepEqual(*profile.destroy, want) {
		t.Fatalf("destroy profile = %+v, want %+v", profile.destroy, want)
	}
	profile.backupStorage = &referenceBackupStorage{versioned: true}
	if err := profile.bindReferenceDestroy(hosting(t, all), value); err != nil || !profile.destroy.StorageVersioningEnabled {
		t.Fatalf("Wasabi require_version_ids was not carried into destroy: %+v, %v", profile.destroy, err)
	}
}

// TestReferenceBackupStorageVersionRequirement checks that the Wasabi
// require_version_ids setting reaches the destroy backup check, and that
// storage without a Wasabi binding requires no version IDs.
func TestReferenceBackupStorageVersionRequirement(t *testing.T) {
	var none *referenceBackupStorage
	if none.requiresVersions() {
		t.Fatal("storage without a Wasabi binding requires version IDs")
	}
	server := referenceBackupTestProfile().server
	scope := []string{backupStorageRead, backupStorageWrite}
	for _, versioned := range []bool{false, true} {
		profile := config.AdapterProfile{ID: referenceStorage, SecretRefs: map[string]config.SecretReference{
			wasabiAccessKeyIDSecret: {PermissionScope: scope}, wasabiSecretAccessKeySecret: {PermissionScope: scope},
		}, Settings: &WasabiSettings{StorageProfileID: referenceStorage, EnvironmentID: referenceEnvironment,
			Container: "reference-backups", KeyPrefix: referenceServer + "/", RequireVersionIDs: versioned}}
		storage, err := referenceWasabiBackupStorage(profile, server, "reference-backups")
		if err != nil || storage.requiresVersions() != versioned {
			t.Fatalf("require_version_ids %v: storage %+v, %v", versioned, storage, err)
		}
	}
}
