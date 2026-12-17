package controllerruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/approval"
	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/workflow"
)

// referenceRestoreCapabilities are needed only when restore is configured.
// The restore plan also inspects, starts and checks readiness with
// capabilities the base reference profile already requires, and reads the
// backup objects with the backup profile's storage.object.get.
var referenceRestoreCapabilities = []referenceCapability{
	{name: "game.compatibility.check", inputStem: "game:compatibility-check"},
	{name: "game.restore", inputStem: "game:restore", mutating: true},
	{name: "game.restore.inspect", inputStem: "game:restore-inspect", outputStem: "game:restore"},
}

var errReferenceRestoreObjectSource = errors.New("reference restore reads backup objects only through staged storage readback")

// bindReferenceRestore enables server.restore for a profile with a restore
// block. Configuration validation already requires the backup profile,
// whose release metadata bindReferenceRelease has bound.
func (p *referenceProfile) bindReferenceRestore(runtime *Runtime, value config.Config) error {
	settings := p.server.Lifecycle.Reference.Restore
	if settings == nil {
		return nil
	}
	game := referenceAdapter{p.server.Adapters.Game, adapter.CategoryGame, referenceRestoreCapabilities}
	if err := validateReferenceAdapter(runtime, value, p.server, game); err != nil {
		return err
	}
	provision := p.provision
	p.restore = &workflow.ServerRestoreProfile{
		ProfileID: p.backup.ProfileID, GameReleaseID: provision.GameReleaseID, GameAdapterID: p.server.Adapters.Game,
		GameVersion: p.backup.GameVersion, GameReleaseDescription: provision.GameReleaseDescription,
		RequiredCompatibilityCheckIDs: slices.Clone(settings.CompatibilityCheckIDs),
		RequiredRestoreCheckIDs:       slices.Clone(settings.RestoreCheckIDs),
		StorageProfileID:              p.server.Adapters.Storage, StorageAdapterID: p.server.Adapters.Storage,
		StorageVersioningEnabled: p.backupStorage.requiresVersions(),
		ReadbackSecretRefs:       p.backupStorage.scopedReferences(backupStorageRead),
		UnitRef:                  provision.UnitRef, ReadinessCheckSetID: provision.ReadinessCheckSetID,
		RequiredReadinessChecks: provision.RequiredChecks,
	}
	if settings.ProvisionFromBackup {
		p.bindReferenceProvisionRestore()
	}
	return nil
}

// ResolveServerRestore returns the restore profile of a server with
// recorded successful provisioning, or ErrUnsupportedOperation without a
// restore block. The profile never claims the target data is empty, so
// every restore needs an approval.
func (p *referenceProfiles) ResolveServerRestore(ctx context.Context, server store.LogicalServer) (workflow.ServerRestoreProfile, error) {
	profile, err := p.deployedProfile(ctx, server)
	if err != nil {
		return workflow.ServerRestoreProfile{}, err
	}
	if profile.restore == nil {
		return workflow.ServerRestoreProfile{}, ErrUnsupportedOperation
	}
	restore := *profile.restore
	restore.RequiredCompatibilityCheckIDs = slices.Clone(restore.RequiredCompatibilityCheckIDs)
	restore.RequiredRestoreCheckIDs = slices.Clone(restore.RequiredRestoreCheckIDs)
	restore.ReadbackSecretRefs = slices.Clone(restore.ReadbackSecretRefs)
	return restore, nil
}

// checkRecordedRestore rechecks every recorded restore step against the
// configured deployment, release and check policies. Each backup readback
// must name an object in the configured backup storage. A step with an
// unpinned capability is refused.
func (p referenceProfile) checkRecordedRestore(server store.LogicalServer, record store.OperationRecord) error {
	if p.restore == nil {
		return ErrUnsupportedOperation
	}
	pins := p.referenceRestorePins(server)
	for _, step := range record.Steps {
		if step.CapabilityName == "storage.object.get" {
			if !p.matchesRestoreReadback(server, step.Input) {
				return errors.New("recorded storage.object.get object does not match the configured backup storage")
			}
			continue
		}
		fields, pinned := pins[step.CapabilityName]
		if !pinned || !matchesReferenceStepPin(step.Input, fields) {
			return fmt.Errorf("recorded %s input does not match the configured reference deployment", step.CapabilityName)
		}
	}
	return nil
}

func (p referenceProfile) referenceRestorePins(server store.LogicalServer) map[string]map[string]any {
	restore := p.restore
	unit := map[string]any{"unit_ref": restore.UnitRef}
	target := map[string]any{"server_id": server.ServerID, "environment_id": server.EnvironmentID, "instance_ref": server.InstanceRef}
	readiness := referenceReadinessPin(p.provision)
	readiness["instance_ref"] = server.InstanceRef
	return map[string]map[string]any{
		"hosting.instance.inspect": {"instance_ref": server.InstanceRef},
		"execution.unit.inspect":   unit,
		"execution.unit.start":     unit,
		"game.compatibility.check": {"target_release": restore.GameReleaseDescription, "required_check_ids": restore.RequiredCompatibilityCheckIDs},
		"game.restore":             {"target": target, "target_release_id": restore.GameReleaseID, "required_check_ids": restore.RequiredRestoreCheckIDs},
		"game.restore.inspect":     {"target": target},
		"game.readiness.check":     readiness,
	}
}

func (p referenceProfile) matchesRestoreReadback(server store.LogicalServer, raw json.RawMessage) bool {
	var input struct {
		ObjectRef referenceBackupObject `json:"object_ref"`
	}
	if json.Unmarshal(raw, &input) != nil {
		return false
	}
	return input.ObjectRef.matches(p.backup, server.EnvironmentID)
}

// newReferenceRestoreWorkflow reads backup metadata from the durable
// operation store and authorizes each restore with an operator-granted
// approval bound to its exact plan. With backup staging, every backup object
// is read back through a durable storage step before game.restore.
func newReferenceRestoreWorkflow(runtime *Runtime, profiles *referenceProfiles, broker workflow.ServerBackupTransferBroker) (*workflow.ServerRestoreWorkflow, error) {
	approvals, err := approval.NewManager(runtime.Store)
	if err != nil {
		return nil, err
	}
	backups, err := workflow.NewStoredRestoreBackupResolver(runtime.Store, runtime.Schemas, refusedRestoreObjects{})
	if err != nil {
		return nil, err
	}
	restore, err := workflow.NewServerRestoreWorkflow(runtime.Store, runtime.Registry, runtime.Schemas, profiles, backups, approvals, referenceReadinessTTL)
	if err != nil {
		return nil, err
	}
	staging, staged := broker.(*workflow.FileServerBackupTransferBroker)
	if !staged {
		return restore, nil
	}
	return restore.WithStagedReadbacks(staging)
}

// refusedRestoreObjects is the object source for a restore planned without
// staged readbacks. The reference runtime never reads backup objects any
// other way, so it refuses.
type refusedRestoreObjects struct{}

func (refusedRestoreObjects) OpenServerRestoreBackupObject(context.Context, store.LogicalServer, string, json.RawMessage) (io.ReadCloser, error) {
	return nil, errReferenceRestoreObjectSource
}

// referenceRestoreWorkflow keeps the restore definition's remaining hooks,
// including readback stream issue, secret references for the exact readback
// attempt, and lifecycle projection.
type referenceRestoreWorkflow struct {
	*workflow.ServerRestoreWorkflow
	guard referenceDispatchGuard
}

func (w referenceRestoreWorkflow) CheckPreconditions(ctx context.Context, record store.OperationRecord, step store.OperationStep) error {
	return w.guard.preconditions(ctx, record, step, w.ServerRestoreWorkflow.CheckPreconditions)
}

func (w referenceRestoreWorkflow) Reconcile(ctx context.Context, record store.OperationRecord, step store.OperationStep) (workflow.Resolution, error) {
	return w.guard.reconcile(ctx, record, step, w.ServerRestoreWorkflow.Reconcile)
}

func (w referenceRestoreWorkflow) HandlePreconditionFailure(ctx context.Context, record store.OperationRecord, step store.OperationStep, cause error) (workflow.Resolution, error) {
	return referencePreconditionFailure(ctx, record, step, cause, w.ServerRestoreWorkflow.HandlePreconditionFailure)
}
