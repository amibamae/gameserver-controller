package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// WithStagedReadbacks returns a workflow that reads every exact object of a
// selected backup through a durable storage step before it creates a provider
// instance. A missing, changed or corrupt object then costs no instance.
func (w *ServerProvisionWorkflow) WithStagedReadbacks(broker *FileServerBackupTransferBroker) (*ServerProvisionWorkflow, error) {
	if w == nil || broker == nil {
		return nil, errors.New("provision workflow and readback staging broker are required")
	}
	configured := *w
	configured.readbacks = broker
	return &configured, nil
}

func (w *ServerProvisionWorkflow) cleanupTerminalOperation(operation store.OperationRecord) {
	if w.readbacks != nil && restorePlanUsesReadbacks(operation) {
		// If immediate cleanup fails, the staging broker's expiry sweep still
		// reclaims the artifact. The durable operation has already finished.
		_ = w.readbacks.CleanupOperation(operation.OperationID)
	}
}

// insertProvisionReadbacks plans the storage reads between the compatibility
// check and the provider create.
func (w *ServerProvisionWorkflow) insertProvisionReadbacks(plan provisionPlan, steps []store.OperationStep) ([]store.OperationStep, error) {
	if w.readbacks == nil || plan.request.RestoreBackup == "" {
		return steps, nil
	}
	var manifest provisionBackupManifest
	if err := json.Unmarshal(plan.backupManifest, &manifest); err != nil {
		return nil, errors.New("decode verified restore manifest")
	}
	readbacks, err := plannedRestoreReadbacks(w.adapters, w.schemas, w.schemas.ProtocolVersion(), manifest, plan.profile.BackupStorageAdapterID)
	if err != nil {
		return nil, err
	}
	create := slices.IndexFunc(steps, func(step store.OperationStep) bool { return step.StepID == provisionCreateStep })
	if create < 0 {
		return nil, errors.New("provision plan has no provider create after its backup readbacks")
	}
	return slices.Insert(steps, create, readbacks...), nil
}

// checkProvisionReadback requires a compatible backup that is still the
// server's selected, verified one, and a step that reads exactly one of its
// objects before any instance exists.
func (w *ServerProvisionWorkflow) checkProvisionReadback(ctx context.Context, operation store.OperationRecord, server store.LogicalServer, request provisionRequest, step store.OperationStep) error {
	if w.readbacks == nil || w.backups == nil {
		return errors.New("planned restore readback requires the staging broker and a trusted backup resolver")
	}
	if len(server.InstanceRef) != 0 || operationStep(operation, provisionCreateStep).Attempt != 0 {
		return errors.New("backup readback must finish before the provider create")
	}
	source, err := w.persistedProvisionBackup(ctx, operation, operationStep(operation, provisionRestoreStep))
	if err != nil {
		return err
	}
	if !provisionCompatibilitySucceeded(operation, w.schemas, source.profile) {
		return errors.New("backup readback requires a complete compatible-backup result")
	}
	result, _, err := w.resolveProvisionRestoreSource(ctx, provisionPlan{operation: operation, request: request, server: server, profile: source.profile})
	if err != nil {
		return err
	}
	if !equalJSON(result, stepField(operationStep(operation, provisionRestoreStep).Input, "source_backup")) {
		return errors.New("the verified backup record changed after planning")
	}
	return validateRestoreReadbackPlan(step, source.manifest, source.profile.BackupStorageAdapterID)
}

// checkProvisionStagedSources opens every staged object, which rechecks its
// recorded result, size and SHA-256. Plans without readbacks have none.
func (w *ServerProvisionWorkflow) checkProvisionStagedSources(ctx context.Context, operation store.OperationRecord) error {
	if !restorePlanUsesReadbacks(operation) {
		return nil
	}
	if w.readbacks == nil {
		return errors.New("planned restore readback requires the staging broker")
	}
	source, err := w.persistedProvisionBackup(ctx, operation, operationStep(operation, provisionRestoreStep))
	if err != nil {
		return err
	}
	for index := range source.manifest.Objects {
		object, err := w.openProvisionBackupObject(ctx, operation, source, index)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("%w: %w", errRestoreReadbackUnavailable, err)
		}
		if err := object.Close(); err != nil {
			return fmt.Errorf("%w: could not close verified restore readback", errRestoreReadbackUnavailable)
		}
	}
	return nil
}

// checkProvisionCapacity refuses a staged restore while no capacity is free,
// before the create is claimed. The server then stays destroyed instead of
// failing without an instance. The create still reserves its slot.
func (w *ServerProvisionWorkflow) checkProvisionCapacity(operation store.OperationRecord, request provisionRequest, profile ServerProvisionProfile) error {
	if !restorePlanUsesReadbacks(operation) {
		return nil
	}
	err := w.capacity.CheckCapacity(provisionCapacityRequest(operation, request, profile), profile.CapacityLimit, profile.CapacityGroupLimit)
	if errors.Is(err, store.ErrCapacityReached) || errors.Is(err, store.ErrCapacityOccupied) || errors.Is(err, store.ErrCapacityConflict) {
		return fmt.Errorf("%w: %w", errProvisionCapacityUnavailable, err)
	}
	return err
}

var errProvisionCapacityUnavailable = errors.New("no managed server capacity is available for the provider create")

// ValidateReadOnlyStepResult requires each storage read to report the exact
// planned object, size and checksum.
func (*ServerProvisionWorkflow) ValidateReadOnlyStepResult(step store.OperationStep, result adapter.InvokeResult) error {
	return validateRestoreReadbackResult(step, result)
}

// provisionReadbackReferences grants only the trusted storage profile's
// opaque read references, and only to the exact running readback attempt.
func (w *ServerProvisionWorkflow) provisionReadbackReferences(ctx context.Context, operation store.OperationRecord, step store.OperationStep) ([]adapter.SecretReference, error) {
	if !restoreReadbackClaimMatches(operation, step) {
		return nil, errors.New("restore storage references require the exact running readback attempt")
	}
	server, request, err := w.provisionPreconditionState(ctx, operation)
	if err != nil {
		return nil, err
	}
	if len(operation.RequestSnapshot.SecretRefs) != 0 || len(request.SecretRefs) != 0 {
		return nil, errRestoreReadbackRequestRefs
	}
	if err := w.checkProvisionReadback(ctx, operation, server, request, step); err != nil {
		return nil, err
	}
	profile, err := w.profiles.ResolveServerProvision(ctx, server, operation.RequestSnapshot.Parameters)
	if err != nil {
		return nil, err
	}
	return cloneRestoreReadbackReferences(w.schemas, profile.ReadbackSecretRefs)
}

// provisionBackupRefusal is the definitive error for a restoring provision
// that stopped with no write left uncertain: an incompatible backup, a
// restore the game adapter confirmed it rejected, no free capacity, or staged
// bytes that can no longer be used.
func provisionBackupRefusal(operation store.OperationRecord, step store.OperationStep, cause error) (Resolution, bool) {
	if provisionBackupIncompatible(operation, step) {
		return Resolution{State: ResolutionDefinitiveError, Error: protocolError("core.restore.incompatible", "safety_blocked",
			"The selected backup did not pass every required compatibility check; no provider instance was created.", operation.OperationID, false, "inspect_operation", false)}, true
	}
	if step.Status != protocolstate.StepPending || step.Attempt != 0 {
		return Resolution{}, false
	}
	if step.StepID == provisionCreateUnitStep && provisionRestoreRejected(operation) {
		return Resolution{State: ResolutionDefinitiveError, Error: protocolError("core.restore.rejected", "provider_failure",
			"The exact restore execution was confirmed rejected.", operation.OperationID, false, "operator_review", false)}, true
	}
	if errors.Is(cause, errProvisionCapacityUnavailable) {
		return Resolution{State: ResolutionDefinitiveError, Error: protocolError("core.capacity.unavailable", "conflict",
			"The capacity limits or an existing reservation leave no room for this server; no provider instance was created.", operation.OperationID, false, "inspect_operation", false)}, true
	}
	if !errors.Is(cause, errRestoreReadbackUnavailable) {
		return Resolution{}, false
	}
	code, message := restoreEvidenceRefusal(cause)
	return Resolution{State: ResolutionDefinitiveError,
		Error: protocolError(code, "safety_blocked", message, operation.OperationID, false, "inspect_operation", true)}, true
}

// provisionRestoreRejected reports whether the inspection confirms that this
// exact restore execution was rejected. The restore itself must have reported
// the same, or an unknown outcome that the inspection settles.
func provisionRestoreRejected(operation store.OperationRecord) bool {
	restore, inspection := operationStep(operation, provisionRestoreStep), operationStep(operation, provisionRestoreInspectStep)
	if restore.Status != protocolstate.StepSucceeded || inspection.Status != protocolstate.StepSucceeded {
		return false
	}
	for _, field := range []string{"backup_id", "environment_id", "source_data_generation_id", "target", "target_data_generation_id", "restore_execution_ref"} {
		if value := stepField(restore.Output, field); len(value) == 0 || !equalJSON(value, stepField(inspection.Output, field)) {
			return false
		}
	}
	input := restore.ResolvedInput
	source := stepField(stepField(input, "source_backup"), "operation_data")
	bound := equalJSON(stepField(inspection.Output, "backup_id"), stepField(source, "backup_id")) &&
		equalJSON(stepField(inspection.Output, "target"), stepField(input, "target")) &&
		equalJSON(stepField(inspection.Output, "target_data_generation_id"), stepField(input, "target_data_generation_id"))
	return bound && stepFieldString(restore.Output, "outcome") != "restored" && stepFieldString(inspection.Output, "outcome") == "rejected"
}

func provisionBackupIncompatible(operation store.OperationRecord, step store.OperationStep) bool {
	if step.StepID != provisionCreateStep && !isRestoreReadback(step) {
		return false
	}
	var request provisionRequest
	if json.Unmarshal(operation.RequestSnapshot.Parameters, &request) != nil || request.RestoreBackup == "" {
		return false
	}
	status := stepField(operationStep(operation, provisionCompatibilityStep).Output, "compatibility_status")
	return string(status) != `"compatible"`
}
