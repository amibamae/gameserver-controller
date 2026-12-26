package controllerruntime

import (
	"context"
	"fmt"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/approval"
	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/workflow"
)

// referenceDestroyCapabilities are needed only when allow_destroy is set. The
// destroy plan also inspects the instance and the execution unit, which the
// base reference profile already requires.
var referenceDestroyCapabilities = []referenceCapability{
	{name: "hosting.instance.destroy", inputStem: "hosting:instance-destroy", mutating: true},
}

// bindReferenceDestroy enables server.destroy for a profile with
// allow_destroy. Configuration validation already requires the backup
// profile whose verified offline backup each destroy names.
func (p *referenceProfile) bindReferenceDestroy(runtime *Runtime, value config.Config) error {
	if !p.server.Lifecycle.Reference.AllowDestroy {
		return nil
	}
	hosting := referenceAdapter{p.server.Adapters.Hosting, adapter.CategoryHosting, referenceDestroyCapabilities}
	if err := validateReferenceAdapter(runtime, value, p.server, hosting); err != nil {
		return err
	}
	p.destroy = &workflow.ServerDestroyProfile{
		UnitRef: p.provision.UnitRef, StorageAdapterID: p.server.Adapters.Storage,
		StorageVersioningEnabled: p.backupStorage.requiresVersions(),
	}
	return nil
}

// ResolveServerDestroy returns the destroy profile of a server with recorded
// successful provisioning, or ErrUnsupportedOperation without allow_destroy.
func (p *referenceProfiles) ResolveServerDestroy(ctx context.Context, server store.LogicalServer) (workflow.ServerDestroyProfile, error) {
	profile, err := p.deployedProfile(ctx, server)
	if err != nil {
		return workflow.ServerDestroyProfile{}, err
	}
	if profile.destroy == nil {
		return workflow.ServerDestroyProfile{}, ErrUnsupportedOperation
	}
	return *profile.destroy, nil
}

// checkRecordedDestroy rechecks every recorded destroy step. The plan
// inspects the instance twice, so each pin applies to all steps of its
// capability, and a step with an unpinned capability is refused.
func (p referenceProfile) checkRecordedDestroy(server store.LogicalServer, record store.OperationRecord) error {
	if p.destroy == nil {
		return ErrUnsupportedOperation
	}
	instance := map[string]any{"instance_ref": server.InstanceRef}
	pins := map[string]map[string]any{
		"hosting.instance.inspect": instance,
		"hosting.instance.destroy": instance,
		"execution.unit.inspect":   {"unit_ref": p.destroy.UnitRef},
	}
	return checkEveryStepPinned(record, pins)
}

// checkEveryStepPinned requires each recorded step to use a capability in pins
// and an input that carries that capability's pinned fields.
func checkEveryStepPinned(record store.OperationRecord, pins map[string]map[string]any) error {
	for _, step := range record.Steps {
		fields, pinned := pins[step.CapabilityName]
		if !pinned || !matchesReferenceStepPin(step.Input, fields) {
			return fmt.Errorf("recorded %s input does not match the configured reference deployment", step.CapabilityName)
		}
	}
	return nil
}

// newReferenceDestroyWorkflow verifies the named backup from the durable
// operation store and authorizes each destroy with an operator-granted
// approval bound to its exact plan.
func newReferenceDestroyWorkflow(runtime *Runtime, profiles *referenceProfiles) (*workflow.ServerDestroyWorkflow, error) {
	approvals, err := approval.NewManager(runtime.Store)
	if err != nil {
		return nil, err
	}
	backups, err := workflow.NewStoredDestroyBackupResolver(runtime.Store, runtime.Schemas, profiles)
	if err != nil {
		return nil, err
	}
	return workflow.NewServerDestroyWorkflow(runtime.Store, runtime.Registry, runtime.Schemas, profiles, backups, approvals)
}

// referenceDestroyWorkflow keeps the destroy definition's remaining hooks.
// It has no precondition failure handler: a refused destroy step waits for
// an operator instead of failing.
type referenceDestroyWorkflow struct {
	*workflow.ServerDestroyWorkflow
	guard referenceDispatchGuard
}

func (w referenceDestroyWorkflow) CheckPreconditions(ctx context.Context, record store.OperationRecord, step store.OperationStep) error {
	return w.guard.preconditions(ctx, record, step, w.ServerDestroyWorkflow.CheckPreconditions)
}

func (w referenceDestroyWorkflow) Reconcile(ctx context.Context, record store.OperationRecord, step store.OperationStep) (workflow.Resolution, error) {
	return w.guard.reconcile(ctx, record, step, w.ServerDestroyWorkflow.Reconcile)
}
