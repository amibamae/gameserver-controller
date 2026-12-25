package controllerruntime

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/workflow"
)

// referenceRecoverAssertionTTL runs from planning, so it covers the save, the
// grace period and the readiness check. An assertion that expires first
// leaves the backend drained.
const referenceRecoverAssertionTTL = 15 * time.Minute

// These capabilities are needed only when recover is configured. The plan
// also inspects, saves and checks readiness with capabilities the base
// reference profile already requires.
var (
	referenceRecoverGameCapabilities = []referenceCapability{
		{name: "game.health.check", inputStem: "game:health-check"},
	}
	referenceRecoverExecutionCapabilities = []referenceCapability{
		{name: "execution.unit.restart", inputStem: "execution:systemd-unit-restart", mutating: true},
	}
	referenceRecoverProxyCapabilities = []referenceCapability{
		{name: "integration.proxy.backend.drain", inputStem: "integrations:proxy-backend-drain", mutating: true},
		{name: "integration.proxy.backend.register", inputStem: "integrations:proxy-backend-register", mutating: true},
	}
)

// checkReferenceJoinMode keeps reference servers off the network unless they
// opt in to recovery, which needs one proxy backend to drain and re-register.
func checkReferenceJoinMode(server config.ServerProfile) error {
	network := ProfileFromConfig(server)
	if server.Lifecycle.Reference.Recover == nil {
		if network.JoinMode != "none" {
			return errors.New("reference lifecycle requires join mode none")
		}
		return nil
	}
	if network.JoinMode != "proxy" || len(network.Backends) != 1 {
		return errors.New("recover requires join mode proxy with exactly one backend")
	}
	return nil
}

// bindReferenceRecover enables server.recover for a profile with a recover
// block. checkReferenceJoinMode has already required its one proxy backend.
func (p *referenceProfile) bindReferenceRecover(runtime *Runtime, value config.Config) error {
	settings := p.server.Lifecycle.Reference.Recover
	if settings == nil {
		return nil
	}
	if err := p.checkRecoverAdapters(runtime, value); err != nil {
		return err
	}
	network := p.server.Network
	backendID := network.Backends[0].ID
	if err := checkRecoverBackendUnshared(value, p.server.ID, network.Proxy, backendID); err != nil {
		return err
	}
	if err := checkRecoverGrace(value.Controller.Defaults, settings.GracePeriodSeconds); err != nil {
		return err
	}
	window, cooldown, err := settings.Durations()
	if err != nil {
		return errors.New("recover window and cooldown are invalid")
	}
	provision := p.provision
	p.recover = &workflow.ServerRecoverProfile{
		GameAdapterID: p.server.Adapters.Game, ExecutionAdapterID: p.server.Adapters.Execution, ProxyAdapterID: network.Proxy,
		GameReleaseID: provision.GameReleaseID, UnitRef: provision.UnitRef, BackendID: backendID,
		HealthCheckIDs:      slices.Clone(settings.HealthCheckIDs),
		ReadinessCheckSetID: provision.ReadinessCheckSetID, RequiredChecks: provision.RequiredChecks,
		GracePeriodSeconds: settings.GracePeriodSeconds,
		Budget:             store.RecoveryBudgetPolicy{MaxAttempts: settings.MaxAttempts, Window: window, Cooldown: cooldown},
	}
	return nil
}

// checkRecoverAdapters requires every capability recovery adds, and a proxy
// adapter bound to the server's own environment.
func (p *referenceProfile) checkRecoverAdapters(runtime *Runtime, value config.Config) error {
	missing := MissingCapabilities(ProfileFromConfig(p.server), p.server.EnvironmentID, runtime.registeredAdapter)
	if len(missing) > 0 {
		return &NetworkError{ServerID: p.server.ID, Missing: missing}
	}
	for _, required := range []referenceAdapter{
		{p.server.Adapters.Game, adapter.CategoryGame, referenceRecoverGameCapabilities},
		{p.server.Adapters.Execution, adapter.CategoryExecution, referenceRecoverExecutionCapabilities},
		{p.server.Network.Proxy, adapter.CategoryIntegration, referenceRecoverProxyCapabilities},
	} {
		if err := validateReferenceAdapter(runtime, value, p.server, required); err != nil {
			return err
		}
	}
	return nil
}

// checkRecoverBackendUnshared refuses a backend ID that another server uses on
// the same proxy, through this adapter or another one. The proxy drains by
// backend ID, so recovering one server would drain the other's players.
func checkRecoverBackendUnshared(value config.Config, serverID, proxy, backendID string) error {
	identity := proxyIdentity(value.Adapters, proxy)
	if wake := wakeServerOnBackend(value.Adapters, identity, backendID); wake != "" {
		return fmt.Errorf("recover requires its own proxy backend; server %s also uses backend %q", wake, backendID)
	}
	for _, other := range value.Servers {
		if other.ID == serverID || other.Network == nil || proxyIdentity(value.Adapters, other.Network.Proxy) != identity {
			continue
		}
		shares := func(backend config.NetworkBackend) bool { return backend.ID == backendID }
		if slices.ContainsFunc(other.Network.Backends, shares) {
			return fmt.Errorf("recover requires its own proxy backend; server %s also uses backend %q", other.ID, backendID)
		}
	}
	return nil
}

// wakeServerOnBackend returns the server that a wake route of the same proxy
// starts for backendID. Wake servers have no network block of their own.
func wakeServerOnBackend(adapters []config.AdapterProfile, identity, backendID string) string {
	for _, profile := range adapters {
		velocity, ok := profile.Settings.(*VelocitySettings)
		if !ok || velocity.Wake == nil || velocity.Wake.BackendID != backendID {
			continue
		}
		if proxyIdentity(adapters, profile.ID) == identity {
			return velocity.Wake.ServerID
		}
	}
	return ""
}

// proxyIdentity names the proxy behind an adapter. A Velocity bridge must report
// the configured proxy_instance_id, so two adapters with the same one reach the
// same proxy. Any other adapter is identified by its own ID.
func proxyIdentity(adapters []config.AdapterProfile, adapterID string) string {
	for _, profile := range adapters {
		if velocity, ok := profile.Settings.(*VelocitySettings); ok && profile.ID == adapterID {
			return "velocity\x00" + velocity.ProxyInstanceID
		}
	}
	return adapterID
}

// checkRecoverGrace refuses a grace period the adapter call cannot outlast.
// Otherwise a slow but clean restart would always end with an unknown outcome.
func checkRecoverGrace(defaults config.Defaults, graceSeconds int64) error {
	timeout, err := time.ParseDuration(defaults.OperationTimeout)
	if err != nil {
		return errors.New("controller.defaults.operation_timeout is invalid")
	}
	if time.Duration(graceSeconds)*time.Second >= timeout {
		return errors.New("recover grace_period_seconds must be shorter than controller.defaults.operation_timeout")
	}
	return nil
}

// ResolveServerRecover returns the recovery policy of a server with recorded
// successful provisioning, or ErrRecoveryNotConfigured without a recover block.
func (p *referenceProfiles) ResolveServerRecover(ctx context.Context, server store.LogicalServer) (workflow.ServerRecoverProfile, error) {
	profile, err := p.deployedProfile(ctx, server)
	if err != nil {
		return workflow.ServerRecoverProfile{}, err
	}
	if profile.recover == nil {
		return workflow.ServerRecoverProfile{}, workflow.ErrRecoveryNotConfigured
	}
	recovery := *profile.recover
	recovery.HealthCheckIDs = slices.Clone(recovery.HealthCheckIDs)
	recovery.RequiredChecks = slices.Clone(recovery.RequiredChecks)
	return recovery, nil
}

// checkRecordedRecover rechecks every recorded recovery step against the
// configured deployment. The plan inspects the unit twice, so each pin applies
// to all steps of its capability, and an unpinned capability is refused.
func (p referenceProfile) checkRecordedRecover(server store.LogicalServer, record store.OperationRecord) error {
	if p.recover == nil {
		return ErrUnsupportedOperation
	}
	pins := p.referenceRecoverPins(server)
	for _, step := range record.Steps {
		fields, pinned := pins[step.CapabilityName]
		if !pinned || !matchesReferenceStepPin(step.Input, fields) {
			return fmt.Errorf("recorded %s input does not match the configured reference deployment", step.CapabilityName)
		}
	}
	return nil
}

func (p referenceProfile) referenceRecoverPins(server store.LogicalServer) map[string]map[string]any {
	recovery := p.recover
	target := map[string]any{"server_id": server.ServerID, "environment_id": server.EnvironmentID, "instance_ref": server.InstanceRef}
	backend := map[string]any{"server_id": server.ServerID, "environment_id": server.EnvironmentID,
		"instance_ref": server.InstanceRef, "backend_id": recovery.BackendID}
	readiness := referenceReadinessPin(p.provision)
	readiness["instance_ref"] = server.InstanceRef
	return map[string]map[string]any{
		"hosting.instance.inspect": {"instance_ref": server.InstanceRef},
		"game.health.check": {"instance_ref": server.InstanceRef, "game_release_id": recovery.GameReleaseID,
			"required_check_ids": recovery.HealthCheckIDs},
		"execution.unit.inspect":          {"unit_ref": recovery.UnitRef},
		"integration.proxy.backend.drain": {"target": backend},
		"game.save.request":               {"target": target, "release_id": recovery.GameReleaseID},
		"execution.unit.restart": {"unit_ref": recovery.UnitRef, "target": target, "release_id": recovery.GameReleaseID,
			"grace_period_seconds": recovery.GracePeriodSeconds, "force": false},
		"game.readiness.check":               readiness,
		"integration.proxy.backend.register": {"target": backend},
	}
}

func newReferenceRecoverWorkflow(runtime *Runtime, profiles *referenceProfiles) (*workflow.ServerRecoverWorkflow, error) {
	return workflow.NewServerRecoverWorkflow(workflow.ServerRecoverConfig{
		Servers: runtime.Store, Adapters: runtime.Registry, Schemas: runtime.Schemas,
		Profiles: profiles, Budget: runtime.Store, AssertionTTL: referenceRecoverAssertionTTL,
	})
}

// referenceRecoverWorkflow keeps the recover definition's remaining hooks,
// including the attempt claim before the drain and lifecycle projection.
type referenceRecoverWorkflow struct {
	*workflow.ServerRecoverWorkflow
	guard referenceDispatchGuard
}

func (w referenceRecoverWorkflow) CheckPreconditions(ctx context.Context, record store.OperationRecord, step store.OperationStep) error {
	return w.guard.preconditions(ctx, record, step, w.ServerRecoverWorkflow.CheckPreconditions)
}

func (w referenceRecoverWorkflow) Reconcile(ctx context.Context, record store.OperationRecord, step store.OperationStep) (workflow.Resolution, error) {
	return w.guard.reconcile(ctx, record, step, w.ServerRecoverWorkflow.Reconcile)
}

func (w referenceRecoverWorkflow) HandlePreconditionFailure(ctx context.Context, record store.OperationRecord, step store.OperationStep, cause error) (workflow.Resolution, error) {
	return referencePreconditionFailure(ctx, record, step, cause, w.ServerRecoverWorkflow.HandlePreconditionFailure)
}
