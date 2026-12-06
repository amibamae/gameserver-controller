package controllerruntime

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const (
	recordedCreateVersion = "1"
	upgradedCreateVersion = "2"
	createCapability      = "hosting.instance.create"
)

// The restarted controller must keep the interrupted create bound to the
// exact version it accepted, even when the new process offers the same name.
func TestReferenceControllerSuspendsInterruptedCreateAfterCapabilityUpgrade(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("reference process adapters require Unix executable file modes")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	f, operationID, providerKey := prepareReferenceInterruptedCreate(t, ctx)

	controller := openReferenceWithUpgradedHosting(t, f, "TestHelperUpgradedReferenceHosting")
	cleanupReferenceController(t, controller)
	assertUpgradedCreateDescriptor(t, controller, upgradedCreateVersion)
	recovered := assertReferenceRecoveredCreate(t, controller, operationID)
	if step := referenceStep(t, recovered, "create-instance"); step.CapabilityVersion != recordedCreateVersion {
		t.Fatalf("recovered create version = %q, want the accepted version 1", step.CapabilityVersion)
	}

	controller.StartRunner(ctx, nil)
	suspended := waitReferenceOperationState(t, ctx, controller, operationID, protocolstate.OperationNeedsOperator)
	assertReferenceCapabilityUpgradeSuspension(t, recovered, suspended)
	assertReferenceLock(t, controller.Store, operationID)
	assertReferenceUnknownCapacity(t, controller.Store, operationID, providerKey)
	assertReferenceNoRestartDispatch(t, f.dir, providerKey)
}

// A newer adapter implementation can reconcile using the exact contract
// recorded by the interrupted operation when it still offers that version.
func TestReferenceControllerReconcilesInterruptedCreateAfterCompatibleUpgrade(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("reference process adapters require Unix executable file modes")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	f, operationID, providerKey := prepareReferenceInterruptedCreate(t, ctx)

	controller := openReferenceWithUpgradedHosting(t, f, "TestHelperCompatibleReferenceHosting")
	cleanupReferenceController(t, controller)
	assertUpgradedCreateDescriptor(t, controller, recordedCreateVersion)
	recovered := assertReferenceRecoveredCreate(t, controller, operationID)

	controller.StartRunner(ctx, nil)
	completed := waitReferenceOperation(t, ctx, controller, operationID)
	assertReferenceUpgradeIdentity(t, recovered, completed)
	if step := referenceStep(t, completed, "create-instance"); step.CapabilityVersion != recordedCreateVersion {
		t.Fatalf("reconciled create version = %q, want the recorded version %s", step.CapabilityVersion, recordedCreateVersion)
	}
	assertReferenceReady(t, controller, completed)
	assertReferenceCreateReconciled(t, controller, f.dir, completed, providerKey)
}

func openReferenceWithUpgradedHosting(t *testing.T, f referenceFixture, testHelper string) *Runtime {
	t.Helper()
	hosting := f.processAdapterYAML(t, referenceHosting, "hosting", false)
	replacement := strings.Replace(hosting, "^TestHelperReferenceAdapter$", "^"+testHelper+"$", 1)
	configText := f.configText(t, false)
	if replacement == hosting || !strings.Contains(configText, hosting) {
		t.Fatal("reference fixture does not contain the original hosting process")
	}
	return f.openConfig(t, strings.Replace(configText, hosting, replacement, 1))
}

func assertUpgradedCreateDescriptor(t *testing.T, controller *Runtime, version string) {
	t.Helper()
	descriptor, err := controller.Registry.Descriptor(referenceHosting)
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(descriptor.Capabilities, func(capability adapter.Capability) bool {
		return capability.Name == createCapability
	})
	if descriptor.ImplementationVersion != "test-2" || idx < 0 || descriptor.Capabilities[idx].Version != version {
		t.Fatalf("restarted hosting process did not advertise implementation test-2 and create version %s", version)
	}
}

func assertReferenceCapabilityUpgradeSuspension(t *testing.T, before, after store.OperationRecord) {
	t.Helper()
	assertReferenceUpgradeIdentity(t, before, after)
	if !reflect.DeepEqual(after.Steps, before.Steps) || len(after.Result) != 0 || after.CompletedAt != nil {
		t.Fatal("capability upgrade changed a recovered step or recorded a terminal result")
	}
	var problem referenceDocument
	if err := json.Unmarshal(after.Error, &problem); err != nil {
		t.Fatalf("decode persisted compatibility problem: %v", err)
	}
	want := referenceDocument{
		"code": "core.compatibility.capability_unavailable", "category": "safety_blocked",
		"message":      "The exact adapter capability recorded for this step is unavailable or incompatible.",
		"operation_id": before.OperationID, "retryable": false,
		"recovery": referenceDocument{"action": "operator_review", "operator_required": true},
	}
	if !reflect.DeepEqual(problem, want) {
		t.Fatalf("persisted compatibility problem = %v, want %v", problem, want)
	}
}

func assertReferenceUpgradeIdentity(t *testing.T, before, after store.OperationRecord) {
	t.Helper()
	if after.OperationID != before.OperationID || after.ProtocolVersion != before.ProtocolVersion ||
		after.SchemaPackageRevision != before.SchemaPackageRevision || after.IdempotencyKey != before.IdempotencyKey {
		t.Fatal("capability upgrade changed the accepted operation identity or protocol contract")
	}
}

func TestHelperUpgradedReferenceHosting(t *testing.T) {
	serveReferenceHostingUpgrade(t, upgradedCreateVersion)
}

func TestHelperCompatibleReferenceHosting(t *testing.T) {
	serveReferenceHostingUpgrade(t, recordedCreateVersion)
}

func serveReferenceHostingUpgrade(t *testing.T, createVersion string) {
	t.Helper()
	if os.Getenv(referenceAdapterEnv) != referenceHosting {
		return
	}
	schemas, err := schemaregistry.Load()
	if err != nil {
		t.Fatal(err)
	}
	descriptor := referenceDescriptor(referenceHosting, schemas.ProtocolVersion())
	descriptor.ImplementationVersion = "test-2"
	for index, capability := range descriptor.Capabilities {
		if capability.Name == createCapability {
			descriptor.Capabilities[index].Version = createVersion
		}
	}
	provider := &referenceProvider{
		Scripted:  fakeadapter.New(descriptor),
		directory: os.Getenv(referenceDirectoryEnv),
	}
	if err := serveReferenceProvider(provider, schemas); err != nil {
		t.Fatal(err)
	}
	os.Exit(0)
}
