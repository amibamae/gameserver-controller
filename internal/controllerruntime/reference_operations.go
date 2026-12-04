package controllerruntime

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/workflow"
)

const referenceReadinessTTL = time.Minute

func registerReferenceOperations(definitions *workflow.Definitions, runtime *Runtime, profiles *referenceProfiles) error {
	if len(profiles.servers) == 0 {
		return nil
	}
	provision, err := workflow.NewServerProvisionWorkflow(runtime.Store, runtime.Store, runtime.Registry, runtime.Schemas, profiles, referenceReadinessTTL)
	if err != nil {
		return err
	}
	stop, err := workflow.NewServerStopWorkflow(runtime.Store, runtime.Registry, runtime.Schemas, profiles)
	if err != nil {
		return err
	}
	start, err := workflow.NewServerStartWorkflow(runtime.Store, runtime.Registry, runtime.Schemas, profiles, referenceReadinessTTL)
	if err != nil {
		return err
	}
	operations := []struct {
		name       string
		definition workflow.Definition
	}{
		{"server.provision", referenceProvisionWorkflow{provision}}, {"server.stop", stop}, {"server.start", start},
	}
	for _, operation := range operations {
		if err := definitions.Register(operation.name, operation.definition); err != nil {
			return err
		}
	}
	return nil
}

// referenceProvisionWorkflow rejects the operation's separate secret channel
// before accepting or dispatching work. The profile resolver receives only
// parameters and cannot inspect these references itself.
type referenceProvisionWorkflow struct {
	*workflow.ServerProvisionWorkflow
}

func (w referenceProvisionWorkflow) BuildPlan(ctx context.Context, record store.OperationRecord) ([]store.OperationStep, error) {
	if err := referenceProvisionSecretPolicy(record); err != nil {
		return nil, err
	}
	return w.ServerProvisionWorkflow.BuildPlan(ctx, record)
}

func (w referenceProvisionWorkflow) CheckPreconditions(ctx context.Context, record store.OperationRecord, step store.OperationStep) error {
	if err := referenceProvisionSecretPolicy(record); err != nil {
		return err
	}
	return w.ServerProvisionWorkflow.CheckPreconditions(ctx, record, step)
}

func referenceProvisionSecretPolicy(record store.OperationRecord) error {
	if len(record.RequestSnapshot.SecretRefs) != 0 {
		return errors.New("reference provision does not support operation snapshot secret references")
	}
	return nil
}

type referenceCapability struct {
	name       string
	inputStem  string
	outputStem string
	version    string
	mutating   bool
}

var referenceHostingCapabilities = []referenceCapability{
	{name: "hosting.instance.create", inputStem: "hosting:instance-create", mutating: true},
	{name: "hosting.instance.wait", inputStem: "hosting:instance-wait"},
	{name: "hosting.instance.inspect", inputStem: "hosting:instance-inspect"},
	{name: "hosting.instance.find_by_resource_key", inputStem: "hosting:instance-find-by-resource-key"},
	{name: "hosting.bootstrap.deliver", inputStem: "hosting:bootstrap-deliver", outputStem: "hosting:bootstrap-execution", mutating: true},
	{name: "hosting.bootstrap.inspect", inputStem: "hosting:bootstrap-inspect", outputStem: "hosting:bootstrap-execution"},
}

var referenceExecutionCapabilities = []referenceCapability{
	{name: "execution.unit.create", inputStem: "execution:systemd-unit-create", mutating: true},
	{name: "execution.unit.start", inputStem: "execution:systemd-unit-start", mutating: true},
	{name: "execution.unit.inspect", inputStem: "execution:systemd-unit-inspect", version: "2"},
	{name: "execution.unit.graceful_stop", inputStem: "execution:systemd-unit-graceful-stop", mutating: true},
}

var referenceGameCapabilities = []referenceCapability{
	{name: "game.install", inputStem: "game:install", mutating: true},
	{name: "game.readiness.check", inputStem: "game:readiness-check", version: "2"},
	{name: "game.save.request", inputStem: "game:save-request", mutating: true},
}

type referenceAdapter struct {
	id           string
	category     adapter.Category
	capabilities []referenceCapability
}

func validateReferenceAdapters(runtime *Runtime, value config.Config, server config.ServerProfile) error {
	adapters := []referenceAdapter{
		{server.Adapters.Hosting, adapter.CategoryHosting, referenceHostingCapabilities},
		{server.Adapters.Execution, adapter.CategoryExecution, referenceExecutionCapabilities},
		{server.Adapters.Game, adapter.CategoryGame, referenceGameCapabilities},
	}
	for _, required := range adapters {
		if err := validateReferenceAdapter(runtime, value, server, required); err != nil {
			return err
		}
	}
	return nil
}

func validateReferenceAdapter(runtime *Runtime, value config.Config, server config.ServerProfile, required referenceAdapter) error {
	descriptor, err := runtime.Registry.Descriptor(required.id)
	if err != nil {
		return fmt.Errorf("reference adapter %q is unavailable: %w", required.id, err)
	}
	if descriptor.AdapterID != required.id || descriptor.Category != required.category {
		return fmt.Errorf("reference adapter %q has the wrong identity or category", required.id)
	}
	if err := validateReferenceAdapterEnvironment(runtime, value.Servers, server, required.id); err != nil {
		return err
	}
	prefix := referenceSchemaPrefix(runtime)
	for _, capability := range required.capabilities {
		if !referenceCapabilityAvailable(descriptor.Capabilities, capability, prefix) {
			return fmt.Errorf("reference adapter %q lacks compatible %s", required.id, capability.name)
		}
	}
	return nil
}

func validateReferenceAdapterEnvironment(runtime *Runtime, servers []config.ServerProfile, server config.ServerProfile, adapterID string) error {
	if bound := runtime.adapterEnvironments[adapterID]; bound != "" {
		if bound == server.EnvironmentID {
			return nil
		}
		return fmt.Errorf("reference adapter %q is bound to a different environment", adapterID)
	}
	// Process adapters report identity and category but have no environment
	// binding. Do not share an unbound executable identity across environments.
	for _, other := range servers {
		if other.EnvironmentID != server.EnvironmentID && usesReferenceAdapter(other.Adapters, adapterID) {
			return fmt.Errorf("unbound reference adapter %q is configured in multiple environments", adapterID)
		}
	}
	return nil
}

func usesReferenceAdapter(adapters config.ServerAdapters, adapterID string) bool {
	return adapters.Hosting == adapterID || adapters.Execution == adapterID || adapters.Game == adapterID
}

func referenceCapabilityAvailable(advertised []adapter.Capability, required referenceCapability, prefix string) bool {
	output := required.outputStem
	if output == "" {
		output = required.inputStem
	}
	for _, capability := range advertised {
		if capability.Name == required.name {
			return matchesReferenceCapability(capability, required, prefix, output)
		}
	}
	return false
}

func matchesReferenceCapability(capability adapter.Capability, required referenceCapability, prefix, output string) bool {
	return capability.Mutating == required.mutating &&
		capability.InputSchemaURI == prefix+required.inputStem+"-input" &&
		capability.OutputSchemaURI == prefix+output+"-output" &&
		referenceCapabilityVersion(capability.Version, required.version)
}

func referenceCapabilityVersion(actual, required string) bool {
	return actual != "" && (required == "" || actual == required)
}

func referenceSchemaPrefix(runtime *Runtime) string {
	return "urn:gameserver-controller:" + runtime.Schemas.ProtocolVersion() + ":"
}
