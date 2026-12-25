package controllerruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/releasemanifest"
	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/workflow"
)

type referenceProfiles struct {
	store   *store.BoltStore
	servers map[string]referenceProfile
}

type referenceProfile struct {
	server    config.ServerProfile
	release   string
	execution string
	unit      referenceResource
	provision workflow.ServerProvisionProfile
	// backup is nil unless lifecycle.reference.backup is configured.
	backup        *workflow.ServerBackupProfile
	backupStorage *referenceBackupStorage
	// destroy is nil unless lifecycle.reference.allow_destroy is set.
	destroy *workflow.ServerDestroyProfile
	// restore is nil unless lifecycle.reference.restore is set.
	restore *workflow.ServerRestoreProfile
	// recover is nil unless lifecycle.reference.recover is set.
	recover *workflow.ServerRecoverProfile
}

type referenceResource struct {
	Adapter     string `json:"adapter_id"`
	Environment string `json:"environment_id"`
	Kind        string `json:"resource_kind"`
	ID          string `json:"external_id"`
}

type referenceCapacity struct {
	limit  int
	groups map[string]int
}

func (c *referenceCapacity) add(settings config.ReferenceLifecycle) error {
	if !referenceIdentifier(settings.Provider, 100) || !referenceIdentifier(settings.CapacityGroup, 100) {
		return errors.New("provider and capacity_group must be bounded identifiers")
	}
	if settings.CapacityGroupLimit < 1 || settings.CapacityLimit < settings.CapacityGroupLimit {
		return errors.New("capacity limits must be positive and the group limit cannot exceed the total limit")
	}
	if c.limit != 0 && c.limit != settings.CapacityLimit {
		return errors.New("all reference servers must use the same total capacity limit")
	}
	if limit, exists := c.groups[settings.CapacityGroup]; exists && limit != settings.CapacityGroupLimit {
		return errors.New("all reference servers in the same capacity group must use the same group limit")
	}
	c.limit = settings.CapacityLimit
	c.groups[settings.CapacityGroup] = settings.CapacityGroupLimit
	return nil
}

func referenceIdentifier(value string, maximum int) bool {
	return value != "" && len(value) <= maximum && !strings.ContainsFunc(value, func(r rune) bool {
		return r <= ' ' || r == 0x7f
	})
}

func newReferenceProfiles(runtime *Runtime, value config.Config, manifest *releasemanifest.Manifest) (*referenceProfiles, error) {
	result := &referenceProfiles{store: runtime.Store, servers: make(map[string]referenceProfile)}
	capacity := referenceCapacity{groups: make(map[string]int)}
	units := make(map[referenceResource]string)
	for _, server := range value.Servers {
		if server.Lifecycle.Reference == nil {
			continue
		}
		profile, err := buildReferenceProfile(runtime, value, server, &capacity)
		if err == nil {
			err = profile.bindReferenceOperations(runtime, value, manifest)
		}
		if err != nil {
			return nil, fmt.Errorf("server %s lifecycle.reference: %w", server.ID, err)
		}
		if existing, used := units[profile.unit]; used {
			return nil, fmt.Errorf("reference servers %s and %s select the same execution unit", existing, server.ID)
		}
		units[profile.unit] = server.ID
		result.servers[server.ID] = profile
	}
	return result, nil
}

// bindReferenceOperations binds the signed release and then each operation the
// profile opts in to.
func (p *referenceProfile) bindReferenceOperations(runtime *Runtime, value config.Config, manifest *releasemanifest.Manifest) error {
	if err := p.bindReferenceRelease(manifest); err != nil {
		return err
	}
	for _, bind := range []func(*Runtime, config.Config) error{p.bindReferenceDestroy, p.bindReferenceRestore, p.bindReferenceRecover} {
		if err := bind(runtime, value); err != nil {
			return err
		}
	}
	return nil
}

func buildReferenceProfile(runtime *Runtime, value config.Config, server config.ServerProfile, capacity *referenceCapacity) (referenceProfile, error) {
	settings := *server.Lifecycle.Reference
	if err := checkReferenceJoinMode(server); err != nil {
		return referenceProfile{}, err
	}
	if !referenceIdentifier(settings.ReleaseChannel, 100) || !referenceIdentifier(settings.ExecutionProfile, 200) {
		return referenceProfile{}, errors.New("release_channel and execution_profile must be bounded identifiers")
	}
	if err := capacity.add(settings); err != nil {
		return referenceProfile{}, err
	}
	if err := validateReferenceAdapters(runtime, value, server); err != nil {
		return referenceProfile{}, err
	}
	storage, err := loadReferenceBackupStorage(runtime, value, server)
	if err != nil {
		return referenceProfile{}, err
	}
	unit := referenceResource{Adapter: server.Adapters.Execution, Environment: server.EnvironmentID, Kind: "systemd-unit", ID: settings.UnitID}
	profile, err := referenceProvisionProfile(settings, unit)
	if err != nil {
		return referenceProfile{}, err
	}
	if err := validateReferenceInputs(runtime, server, profile); err != nil {
		return referenceProfile{}, err
	}
	return referenceProfile{server: server, release: settings.ReleaseChannel, execution: settings.ExecutionProfile, unit: unit, provision: profile, backupStorage: storage}, nil
}

func referenceProvisionProfile(settings config.ReferenceLifecycle, unit referenceResource) (workflow.ServerProvisionProfile, error) {
	values := []struct {
		name string
		raw  any
	}{
		{"os", settings.OS}, {"bootstrap", settings.Bootstrap},
		{"artifact_checksum", settings.ArtifactChecksum}, {"unit_id", unit},
	}
	encoded := make([]json.RawMessage, len(values))
	for index, field := range values {
		raw, err := json.Marshal(field.raw)
		if err != nil {
			return workflow.ServerProvisionProfile{}, fmt.Errorf("%s must use JSON-compatible data", field.name)
		}
		encoded[index] = raw
	}
	checks := make([]workflow.ReadinessRequirement, len(settings.RequiredChecks))
	for index, check := range settings.RequiredChecks {
		checks[index] = workflow.ReadinessRequirement{CheckID: check.CheckID, CheckVersion: check.CheckVersion}
	}
	return workflow.ServerProvisionProfile{
		Provider: settings.Provider, CapacityGroup: settings.CapacityGroup, CapacityLimit: settings.CapacityLimit,
		CapacityGroupLimit: settings.CapacityGroupLimit, RegionID: settings.RegionID, PlanID: settings.PlanID,
		OS: encoded[0], Bootstrap: encoded[1], GameReleaseID: settings.GameReleaseID,
		ArtifactURI: settings.ArtifactURI, ArtifactChecksum: encoded[2], UnitRef: encoded[3],
		ReadinessCheckSetID: settings.ReadinessCheckSetID, RequiredChecks: checks,
	}, nil
}

func validateReferenceInputs(runtime *Runtime, server config.ServerProfile, profile workflow.ServerProvisionProfile) error {
	// The provider assigns the instance ID. The placeholder supplies only the
	// shape needed to validate the pinned portions of the capability inputs.
	instance := referenceResource{Adapter: server.Adapters.Hosting, Environment: server.EnvironmentID, Kind: "instance", ID: "unallocated"}
	target := map[string]any{"server_id": server.ID, "environment_id": server.EnvironmentID, "instance_ref": instance}
	inputs := []struct {
		schema string
		value  any
	}{
		{"hosting:instance-create-input", map[string]any{"server_id": server.ID, "environment_id": server.EnvironmentID,
			"resource_key": "gsc-" + strings.Repeat("0", 64), "region_id": profile.RegionID, "plan_id": profile.PlanID, "os": profile.OS}},
		{"hosting:bootstrap-deliver-input", map[string]any{"instance_ref": instance, "bootstrap": profile.Bootstrap}},
		{"execution:systemd-unit-create-input", map[string]any{"unit_ref": profile.UnitRef, "target": target,
			"release_id": profile.GameReleaseID, "start": false,
			"unit_definition": referenceUnitDefinition(profile)}},
		{"game:readiness-check-input", map[string]any{"server_id": server.ID, "environment_id": server.EnvironmentID, "instance_ref": instance,
			"game_release_id": profile.GameReleaseID, "readiness_check_set_id": profile.ReadinessCheckSetID, "required_checks": profile.RequiredChecks}},
	}
	for _, input := range inputs {
		raw, err := json.Marshal(input.value)
		if err != nil {
			return fmt.Errorf("cannot encode configured input for %s", input.schema)
		}
		if err := runtime.Schemas.ValidateJSON(referenceSchemaPrefix(runtime)+input.schema, raw); err != nil {
			return fmt.Errorf("configured input does not satisfy %s", input.schema)
		}
	}
	return nil
}

func (p *referenceProfiles) forServer(ctx context.Context, server store.LogicalServer) (referenceProfile, error) {
	if err := ctx.Err(); err != nil {
		return referenceProfile{}, err
	}
	profile, ok := p.servers[server.ServerID]
	if !ok || profile.server.EnvironmentID != server.EnvironmentID {
		return referenceProfile{}, ErrUnsupportedOperation
	}
	if !profile.matchesDefinition(server) {
		return referenceProfile{}, errors.New("persisted logical server definition does not match its configured reference profile")
	}
	return profile, nil
}

func (p referenceProfile) matchesDefinition(server store.LogicalServer) bool {
	adapters := p.server.Adapters
	return p.matchesHostingStorage(server, adapters) &&
		p.matchesGameExecution(server, adapters) && server.NetworkProfile == ""
}

func (p referenceProfile) matchesHostingStorage(server store.LogicalServer, adapters config.ServerAdapters) bool {
	return server.HostingProfile == adapters.Hosting && server.StorageProfile == adapters.Storage
}

func (p referenceProfile) matchesGameExecution(server store.LogicalServer, adapters config.ServerAdapters) bool {
	return server.GameAdapterID == adapters.Game && server.ReleaseChannel == p.release &&
		server.ExecutionAdapterID == adapters.Execution && server.ExecutionProfile == p.execution
}

type referenceProvisionSelection struct {
	HostingAdapterID string            `json:"hosting_adapter_id"`
	RestoreBackupID  string            `json:"restore_backup_id"`
	NetworkProfile   string            `json:"network_profile"`
	FirewallPolicy   string            `json:"firewall_policy_ref"`
	SSHKeys          []string          `json:"ssh_key_refs"`
	Secrets          []json.RawMessage `json:"secret_refs"`
	Labels           map[string]string `json:"labels"`
}

func (s referenceProvisionSelection) hasUnsupportedSelectors() bool {
	return !s.defaultsNetwork() || len(s.Secrets) != 0 || len(s.Labels) != 0
}

func (s referenceProvisionSelection) defaultsNetwork() bool {
	return s.NetworkProfile == "" && s.FirewallPolicy == "" && len(s.SSHKeys) == 0
}

func (p *referenceProfiles) ResolveServerProvision(ctx context.Context, server store.LogicalServer, request json.RawMessage) (workflow.ServerProvisionProfile, error) {
	profile, err := p.forServer(ctx, server)
	if err != nil {
		return workflow.ServerProvisionProfile{}, err
	}
	if err := profile.checkProvisionSelection(request); err != nil {
		return workflow.ServerProvisionProfile{}, err
	}
	provision := profile.provision
	provision.RequiredCompatibilityCheckIDs = slices.Clone(provision.RequiredCompatibilityCheckIDs)
	provision.RequiredRestoreCheckIDs = slices.Clone(provision.RequiredRestoreCheckIDs)
	provision.ReadbackSecretRefs = slices.Clone(provision.ReadbackSecretRefs)
	return provision, nil
}

func (p referenceProfile) checkProvisionSelection(request json.RawMessage) error {
	var selection referenceProvisionSelection
	if json.Unmarshal(request, &selection) != nil {
		return errors.New("decode reference provision selectors")
	}
	if selection.HostingAdapterID != p.server.Adapters.Hosting {
		return errors.New("requested hosting adapter does not match the configured reference profile")
	}
	if selection.hasUnsupportedSelectors() || (selection.RestoreBackupID != "" && !p.provisionsFromBackup()) {
		return errors.New("reference provision supports only a fresh host without request-specific backup, network, firewall, SSH, secret or label overrides")
	}
	return nil
}

func (p *referenceProfiles) ResolveServerStart(ctx context.Context, server store.LogicalServer) (workflow.ServerStartProfile, error) {
	profile, err := p.deployedProfile(ctx, server)
	if err != nil {
		return workflow.ServerStartProfile{}, err
	}
	data := profile.provision
	return workflow.ServerStartProfile{GameReleaseID: data.GameReleaseID, UnitRef: data.UnitRef,
		ReadinessCheckSetID: data.ReadinessCheckSetID, RequiredChecks: data.RequiredChecks}, nil
}

func (p *referenceProfiles) ResolveServerStop(ctx context.Context, server store.LogicalServer) (workflow.ServerStopProfile, error) {
	profile, err := p.deployedProfile(ctx, server)
	if err != nil {
		return workflow.ServerStopProfile{}, err
	}
	return workflow.ServerStopProfile{GameReleaseID: profile.provision.GameReleaseID, UnitRef: profile.provision.UnitRef,
		ProxyRouted: ProfileFromConfig(profile.server).JoinMode != "none"}, nil
}

func (p *referenceProfiles) deployedProfile(ctx context.Context, server store.LogicalServer) (referenceProfile, error) {
	profile, err := p.forServer(ctx, server)
	if err != nil {
		return referenceProfile{}, err
	}
	operationID := referenceProvisionOperation(server.LifecycleEvents)
	if operationID == "" {
		return referenceProfile{}, errors.New("reference runtime requires recorded successful provisioning for this server")
	}
	record, err := p.store.GetOperation(operationID)
	if err != nil {
		return referenceProfile{}, fmt.Errorf("load reference provisioning evidence: %w", err)
	}
	if err := profile.checkDeployment(server, record.Record); err != nil {
		return referenceProfile{}, err
	}
	return profile, nil
}

func referenceProvisionOperation(events []store.LogicalServerStateEvent) string {
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].OperationType == "server.provision" && events[i].ToState == protocolstate.ServerReady {
			return events[i].OperationID
		}
	}
	return ""
}

type referenceProvisionResult struct {
	Data struct {
		Instance referenceResource `json:"instance_ref"`
		Game     struct {
			Adapter string `json:"adapter_id"`
			Release string `json:"release_ref"`
		} `json:"game"`
		Execution struct {
			Adapter string            `json:"adapter_id"`
			Unit    referenceResource `json:"unit_ref"`
		} `json:"execution"`
	} `json:"operation_data"`
}

func (p referenceProfile) checkDeployment(server store.LogicalServer, operation store.OperationRecord) error {
	if !referenceProvisionSucceeded(server, operation) {
		return errors.New("stored provisioning operation did not succeed for this server")
	}
	var result referenceProvisionResult
	var instance referenceResource
	if json.Unmarshal(operation.Result, &result) != nil || json.Unmarshal(server.InstanceRef, &instance) != nil {
		return errors.New("stored provisioning evidence is invalid")
	}
	if instance.Kind != "instance" || instance != result.Data.Instance || !p.matchesDeployment(result, instance) {
		return errors.New("configured reference release and unit do not match the currently attached provisioned instance")
	}
	steps, _ := splitReferenceReadbacks(operation.Steps)
	return checkReferenceStepPins(steps, []referenceStepPin{referenceUnitCreatePin(p.provision)})
}

func referenceProvisionSucceeded(server store.LogicalServer, operation store.OperationRecord) bool {
	return operation.OperationType == "server.provision" && operation.Status == protocolstate.OperationSucceeded &&
		operation.Target.ServerID == server.ServerID && operation.Target.EnvironmentID == server.EnvironmentID
}

func (p referenceProfile) matchesDeployment(result referenceProvisionResult, instance referenceResource) bool {
	return p.matchesInstance(instance) && result.Data.Game.Adapter == p.server.Adapters.Game &&
		result.Data.Game.Release == p.provision.GameReleaseID && p.matchesUnit(result)
}

func (p referenceProfile) matchesInstance(instance referenceResource) bool {
	return instance.Adapter == p.server.Adapters.Hosting && instance.Environment == p.server.EnvironmentID && instance.ID != ""
}

func (p referenceProfile) matchesUnit(result referenceProvisionResult) bool {
	return result.Data.Execution.Adapter == p.server.Adapters.Execution && result.Data.Execution.Unit == p.unit
}

// checkRecordedStep rechecks membership and immutable plan inputs without
// replacing them. In-flight work may resume against the same deployment only.
func (p *referenceProfiles) checkRecordedStep(ctx context.Context, record store.OperationRecord, step store.OperationStep) error {
	stored, err := p.store.GetLogicalServer(record.Target.EnvironmentID, record.Target.ServerID)
	if err != nil {
		return err
	}
	profile, err := p.profileForRecordedOperation(ctx, stored.Record, record.OperationType)
	if err != nil {
		return err
	}
	if !profile.allowsStepAdapter(step) {
		return errors.New("the recorded step's adapter is not configured for its category and server environment")
	}
	switch record.OperationType {
	case "server.provision":
		return p.checkRecordedProvision(record, step, profile)
	case "server.backup":
		return profile.checkRecordedBackup(stored.Record, record)
	case "server.destroy":
		return profile.checkRecordedDestroy(stored.Record, record)
	case "server.restore":
		return profile.checkRecordedRestore(stored.Record, record)
	case "server.recover":
		return profile.checkRecordedRecover(stored.Record, record)
	default:
		return profile.checkRecordedRuntime(stored.Record, record)
	}
}

func (p *referenceProfiles) profileForRecordedOperation(ctx context.Context, server store.LogicalServer, operationType string) (referenceProfile, error) {
	switch operationType {
	case "server.provision":
		return p.forServer(ctx, server)
	case "server.start", "server.stop", "server.backup", "server.destroy", "server.restore", "server.recover":
		return p.deployedProfile(ctx, server)
	default:
		return referenceProfile{}, ErrUnsupportedOperation
	}
}

func (p referenceProfile) allowsStepAdapter(step store.OperationStep) bool {
	category, _, _ := strings.Cut(step.CapabilityName, ".")
	adapters := p.server.Adapters
	switch adapter.Category(category) {
	case adapter.CategoryHosting:
		return step.AdapterID == adapters.Hosting
	case adapter.CategoryExecution:
		return step.AdapterID == adapters.Execution
	case adapter.CategoryGame:
		return step.AdapterID == adapters.Game
	case adapter.CategoryStorage:
		return step.AdapterID == adapters.Storage
	case adapter.CategoryIntegration:
		return p.recover != nil && step.AdapterID == p.recover.ProxyAdapterID
	default:
		return false
	}
}

func (p *referenceProfiles) checkRecordedProvision(record store.OperationRecord, step store.OperationStep, profile referenceProfile) error {
	if err := referenceProvisionSecretPolicy(record); err != nil {
		return err
	}
	if err := profile.checkProvisionSelection(record.RequestSnapshot.Parameters); err != nil {
		return err
	}
	if err := profile.checkRecordedProvisionSteps(record); err != nil {
		return err
	}
	return p.checkRecordedCapacity(record, step, profile)
}

func (p *referenceProfiles) checkRecordedCapacity(record store.OperationRecord, step store.OperationStep, profile referenceProfile) error {
	beforeCreate := referenceStepPrecedesCreate(record, step)
	reservation, err := p.store.GetCapacityReservation(record.OperationID)
	if err != nil {
		if beforeCreate && errors.Is(err, store.ErrCapacityNotFound) {
			return nil
		}
		return err
	}
	if !profile.matchesReservation(reservation) {
		return errors.New("the recorded capacity reservation does not match its configured provider, group or target")
	}
	return nil
}

func (p referenceProfile) matchesReservation(reservation store.CapacityReservation) bool {
	targetMatches := reservation.ServerID == p.server.ID && reservation.EnvironmentID == p.server.EnvironmentID
	return targetMatches && reservation.Provider == p.provision.Provider &&
		reservation.CapacityGroup == p.provision.CapacityGroup &&
		reservation.ProviderAdapterID == p.server.Adapters.Hosting
}

type referenceStepPin struct {
	capability string
	fields     map[string]any
}

func referenceProvisionPins(profile workflow.ServerProvisionProfile) []referenceStepPin {
	return []referenceStepPin{
		{"hosting.instance.create", map[string]any{"region_id": profile.RegionID, "plan_id": profile.PlanID, "os": profile.OS}},
		{"hosting.bootstrap.deliver", map[string]any{"bootstrap": profile.Bootstrap}},
		referenceUnitCreatePin(profile),
		{"execution.unit.start", map[string]any{"unit_ref": profile.UnitRef}},
		{"execution.unit.inspect", map[string]any{"unit_ref": profile.UnitRef}},
		{"game.install", map[string]any{"release_id": profile.GameReleaseID}},
		{"game.readiness.check", referenceReadinessPin(profile)},
	}
}

func referenceUnitCreatePin(profile workflow.ServerProvisionProfile) referenceStepPin {
	return referenceStepPin{"execution.unit.create", map[string]any{"unit_ref": profile.UnitRef, "release_id": profile.GameReleaseID,
		"unit_definition": referenceUnitDefinition(profile)}}
}

func referenceUnitDefinition(profile workflow.ServerProvisionProfile) map[string]any {
	return map[string]any{"artifact_uri": profile.ArtifactURI, "checksum": profile.ArtifactChecksum}
}
func referenceReadinessPin(profile workflow.ServerProvisionProfile) map[string]any {
	return map[string]any{"game_release_id": profile.GameReleaseID, "readiness_check_set_id": profile.ReadinessCheckSetID, "required_checks": profile.RequiredChecks}
}

func (p referenceProfile) checkRecordedRuntime(server store.LogicalServer, record store.OperationRecord) error {
	profile := p.provision
	pins := []referenceStepPin{
		{"hosting.instance.inspect", map[string]any{"instance_ref": server.InstanceRef}},
		{"execution.unit.inspect", map[string]any{"unit_ref": profile.UnitRef}},
	}
	if record.OperationType == "server.start" {
		readiness := referenceReadinessPin(profile)
		readiness["instance_ref"] = server.InstanceRef
		pins = append(pins, referenceStepPin{"game.readiness.check", readiness},
			referenceStepPin{"execution.unit.start", map[string]any{"unit_ref": profile.UnitRef}})
	} else {
		target := map[string]any{"server_id": server.ServerID, "environment_id": server.EnvironmentID, "instance_ref": server.InstanceRef}
		pins = append(pins, referenceStepPin{"game.save.request", map[string]any{"target": target, "release_id": profile.GameReleaseID}},
			referenceStepPin{"execution.unit.graceful_stop", map[string]any{"unit_ref": profile.UnitRef}})
	}
	return checkReferenceStepPins(record.Steps, pins)
}

func checkReferenceStepPins(steps []store.OperationStep, pins []referenceStepPin) error {
	inputs := make(map[string]json.RawMessage, len(steps))
	for _, step := range steps {
		if _, exists := inputs[step.CapabilityName]; exists {
			return errors.New("the recorded reference plan contains a duplicate capability")
		}
		inputs[step.CapabilityName] = step.Input
	}
	for _, pin := range pins {
		if !matchesReferenceStepPin(inputs[pin.capability], pin.fields) {
			return fmt.Errorf("recorded %s input does not match the configured reference deployment", pin.capability)
		}
	}
	return nil
}

func matchesReferenceStepPin(raw json.RawMessage, expected map[string]any) bool {
	var input map[string]json.RawMessage
	if json.Unmarshal(raw, &input) != nil {
		return false
	}
	for field, value := range expected {
		wanted, err := json.Marshal(value)
		if err != nil || !sameReferenceJSON(input[field], wanted) {
			return false
		}
	}
	return true
}

func sameReferenceJSON(left, right []byte) bool {
	a, err := schemaregistry.ParseStrictJSON(left)
	if err != nil {
		return false
	}
	b, err := schemaregistry.ParseStrictJSON(right)
	return err == nil && reflect.DeepEqual(a, b)
}
