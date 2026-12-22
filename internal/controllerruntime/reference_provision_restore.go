package controllerruntime

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"

	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/workflow"
)

// bindReferenceProvisionRestore lets server.provision restore a destroyed
// server's last verified backup with the already bound restore profile.
func (p *referenceProfile) bindReferenceProvisionRestore() {
	restore := p.restore
	p.provision.BackupStorageProfileID = restore.StorageProfileID
	p.provision.BackupStorageAdapterID = restore.StorageAdapterID
	p.provision.BackupStorageVersioningEnabled = restore.StorageVersioningEnabled
	p.provision.RequiredCompatibilityCheckIDs = slices.Clone(restore.RequiredCompatibilityCheckIDs)
	p.provision.RequiredRestoreCheckIDs = slices.Clone(restore.RequiredRestoreCheckIDs)
	p.provision.ReadbackSecretRefs = slices.Clone(restore.ReadbackSecretRefs)
}

// provisionsFromBackup reports whether the profile opted in to restoring a
// backup while provisioning.
func (p referenceProfile) provisionsFromBackup() bool {
	return p.restore != nil && p.provision.BackupStorageAdapterID != ""
}

// newReferenceProvisionWorkflow resolves a selected backup only from the
// durable operation store and reads its objects only through staged storage
// readbacks. Without backup staging no profile can opt in to that restore.
func newReferenceProvisionWorkflow(runtime *Runtime, profiles *referenceProfiles, broker workflow.ServerBackupTransferBroker) (*workflow.ServerProvisionWorkflow, error) {
	backups, err := workflow.NewStoredProvisionBackupResolver(runtime.Store, runtime.Schemas, refusedRestoreObjects{})
	if err != nil {
		return nil, err
	}
	provision, err := workflow.NewServerProvisionWorkflow(runtime.Store, runtime.Store, runtime.Registry, runtime.Schemas, profiles, referenceReadinessTTL, backups)
	if err != nil {
		return nil, err
	}
	if provision, err = provision.WithOperatorResumes(runtime.Store); err != nil {
		return nil, err
	}
	staging, staged := broker.(*workflow.FileServerBackupTransferBroker)
	if !staged {
		return provision, nil
	}
	return provision.WithStagedReadbacks(staging)
}

func (refusedRestoreObjects) OpenServerProvisionBackupObject(context.Context, store.LogicalServer, string, json.RawMessage) (io.ReadCloser, error) {
	return nil, errReferenceRestoreObjectSource
}

// splitReferenceReadbacks separates the storage reads, of which a plan has
// one for each backup object, from the steps whose capability is unique.
func splitReferenceReadbacks(steps []store.OperationStep) (unique, readbacks []store.OperationStep) {
	for _, step := range steps {
		if step.CapabilityName == "storage.object.get" {
			readbacks = append(readbacks, step)
		} else {
			unique = append(unique, step)
		}
	}
	return unique, readbacks
}

// checkRecordedProvisionSteps rechecks the recorded plan against the
// configured deployment. A plan with backup steps also needs the opt-in, its
// exact check policies, and objects in the configured backup storage.
func (p referenceProfile) checkRecordedProvisionSteps(record store.OperationRecord) error {
	steps, readbacks := splitReferenceReadbacks(record.Steps)
	pins := referenceProvisionPins(p.provision)
	restores := slices.ContainsFunc(steps, func(step store.OperationStep) bool { return step.CapabilityName == "game.restore" })
	if restores || len(readbacks) != 0 {
		if !p.provisionsFromBackup() {
			return errors.New("the recorded plan restores a backup, which this reference profile does not allow")
		}
		pins = append(pins, referenceProvisionRestorePins(p.provision)...)
	}
	for _, step := range readbacks {
		if !p.matchesRestoreReadback(store.LogicalServer{EnvironmentID: p.server.EnvironmentID}, step.Input) {
			return errors.New("recorded storage.object.get object does not match the configured backup storage")
		}
	}
	return checkReferenceStepPins(steps, pins)
}

func referenceProvisionRestorePins(profile workflow.ServerProvisionProfile) []referenceStepPin {
	return []referenceStepPin{
		{"game.compatibility.check", map[string]any{"target_release": profile.GameReleaseDescription, "required_check_ids": profile.RequiredCompatibilityCheckIDs}},
		{"game.restore", map[string]any{"target_release_id": profile.GameReleaseID, "required_check_ids": profile.RequiredRestoreCheckIDs}},
	}
}

// referenceStepPrecedesCreate reports whether step runs before the plan's
// provider create is first dispatched, when no capacity is reserved yet:
// that create itself, or a read that verifies the selected backup.
func referenceStepPrecedesCreate(record store.OperationRecord, step store.OperationStep) bool {
	switch step.CapabilityName {
	case "hosting.instance.create":
		return step.Attempt == 0
	case "game.compatibility.check", "storage.object.get":
		return slices.ContainsFunc(record.Steps, func(planned store.OperationStep) bool {
			return planned.CapabilityName == "hosting.instance.create" && planned.Attempt == 0
		})
	default:
		return false
	}
}
