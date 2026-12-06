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

	controller := openReferenceWithUpgradedHosting(t, f)
	cleanupReferenceController(t, controller)
	assertUpgradedCreateDescriptor(t, controller)
	recovered := assertReferenceRecoveredCreate(t, controller, operationID)
	if step := referenceStep(t, recovered, "create-instance"); step.CapabilityVersion != "1" {
		t.Fatalf("recovered create version = %q, want the accepted version 1", step.CapabilityVersion)
	}

	controller.StartRunner(ctx, nil)
	suspended := waitReferenceOperationState(t, ctx, controller, operationID, protocolstate.OperationNeedsOperator)
	assertReferenceCapabilityUpgradeSuspension(t, recovered, suspended)
	assertReferenceLock(t, controller.Store, operationID)
	assertReferenceUnknownCapacity(t, controller.Store, operationID, providerKey)
	assertReferenceNoRestartDispatch(t, f.dir, providerKey)
}

func openReferenceWithUpgradedHosting(t *testing.T, f referenceFixture) *Runtime {
	t.Helper()
	hosting := f.processAdapterYAML(t, referenceHosting, "hosting", false)
	replacement := strings.Replace(hosting, "^TestHelperReferenceAdapter$", "^TestHelperUpgradedReferenceHosting$", 1)
	configText := f.configText(t, false)
	if replacement == hosting || !strings.Contains(configText, hosting) {
		t.Fatal("reference fixture does not contain the original hosting process")
	}
	return f.openConfig(t, strings.Replace(configText, hosting, replacement, 1))
}

func assertUpgradedCreateDescriptor(t *testing.T, controller *Runtime) {
	t.Helper()
	descriptor, err := controller.Registry.Descriptor(referenceHosting)
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(descriptor.Capabilities, func(capability adapter.Capability) bool {
		return capability.Name == createCapability
	})
	if idx < 0 || descriptor.Capabilities[idx].Version != upgradedCreateVersion {
		t.Fatalf("restarted hosting process did not advertise create version %s", upgradedCreateVersion)
	}
}

func assertReferenceCapabilityUpgradeSuspension(t *testing.T, before, after store.OperationRecord) {
	t.Helper()
	if after.OperationID != before.OperationID || after.ProtocolVersion != before.ProtocolVersion ||
		after.SchemaPackageRevision != before.SchemaPackageRevision || after.IdempotencyKey != before.IdempotencyKey {
		t.Fatal("capability upgrade changed the accepted operation identity or protocol contract")
	}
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

func TestHelperUpgradedReferenceHosting(t *testing.T) {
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
			descriptor.Capabilities[index].Version = upgradedCreateVersion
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
