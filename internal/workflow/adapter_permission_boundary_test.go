package workflow

import (
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
)

func TestAdapterAdvertisedPermissionCannotBypassCoreSecretAuthorization(t *testing.T) {
	fixture := newEngineFixture(t, "adapter-permission-boundary", "1", nil)
	descriptor := fixture.adapter.Descriptor()
	descriptor.RequiredPermissions = []string{"server.backup"}
	descriptor.Capabilities[0].RequiredPermissions = []string{"server.backup"}
	advertiser := fakeadapter.New(descriptor)

	registry, err := adapter.NewRegistry(workflowTestSchemas(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(advertiser); err != nil {
		t.Fatal(err)
	}
	definitions := NewDefinitions()
	if err := definitions.Register(testOperationType, secretFailingDefinition{fixture.definition}); err != nil {
		t.Fatal(err)
	}
	engine, err := NewEngine(fixture.store, registry, fixture.engine.schemas, definitions, fixture.authorizer, time.Minute, 3)
	if err != nil {
		t.Fatal(err)
	}
	fixture.adapter = advertiser
	want := dispatchOutcome{Operation: "failed", Step: "failed",
		StepError: "core.workflow.secret_reference_failed", OperationError: "core.workflow.secret_reference_failed"}
	if got := observeDispatch(t, fixture, engine); got != want {
		t.Fatalf("outcome = %+v, want core secret refusal before dispatch: %+v", got, want)
	}
}
