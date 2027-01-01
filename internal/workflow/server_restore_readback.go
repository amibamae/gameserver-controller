package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const restoreReadbackStepPrefix = "read-backup-object-"

var (
	errRestoreReadbackUnavailable = errors.New("verified restore readback is unavailable or invalid")
	errRestoreRuntimeUnconfirmed  = errors.New("restore dispatch requires the runtime to remain stopped")
)

// WithStagedReadbacks returns a workflow that retrieves each exact backup
// object through a durable storage step before supplying bytes to game.restore.
func (w *ServerRestoreWorkflow) WithStagedReadbacks(broker *FileServerBackupTransferBroker) (*ServerRestoreWorkflow, error) {
	if w == nil || broker == nil {
		return nil, errors.New("restore workflow and readback staging broker are required")
	}
	configured := *w
	configured.readbacks = broker
	return &configured, nil
}

func (w *ServerRestoreWorkflow) cleanupTerminalOperation(operation store.OperationRecord) {
	if w.readbacks != nil && restorePlanUsesReadbacks(operation) {
		// If immediate cleanup fails, the staging broker's expiry sweep still
		// reclaims the artifact. The durable operation has already finished.
		_ = w.readbacks.CleanupOperation(operation.OperationID)
	}
}

func (w *ServerRestoreWorkflow) insertRestoreReadbacks(version string, plan restorePlan, steps []store.OperationStep) ([]store.OperationStep, error) {
	if w.readbacks == nil {
		return steps, nil
	}
	readbacks, err := plannedRestoreReadbacks(w.adapters, w.schemas, version, plan.manifest, plan.profile.StorageAdapterID)
	if err != nil {
		return nil, err
	}
	inspect := slices.IndexFunc(steps, func(step store.OperationStep) bool { return step.StepID == restoreInspectRuntimeStep })
	if inspect < 0 {
		return nil, errors.New("restore plan has no runtime inspection before apply")
	}
	return slices.Insert(steps, inspect, readbacks...), nil
}

// plannedRestoreReadbacks plans one exact storage read for each manifest
// object, pinned to its immutable reference, size and SHA-256.
func plannedRestoreReadbacks(adapters adapterRuntime, schemas schemaRuntime, version string, manifest provisionBackupManifest, adapterID string) ([]store.OperationStep, error) {
	capability, err := exactCapability(adapters, adapterID, adapter.CategoryStorage, "storage.object.get",
		"urn:gameserver-controller:"+version+":storage:object-get-input", "urn:gameserver-controller:"+version+":storage:object-get-output", false)
	if err != nil {
		return nil, err
	}
	readbacks := make([]store.OperationStep, 0, len(manifest.Objects))
	for index := range manifest.Objects {
		step := plannedRestoreReadback(manifest, index, adapterID)
		if err := schemas.ValidateJSON(capability.InputSchemaURI, step.Input); err != nil {
			return nil, fmt.Errorf("planned restore readback input does not match its capability schema: %w", err)
		}
		step.CapabilityVersion = capability.Version
		readbacks = append(readbacks, step)
	}
	return readbacks, nil
}

func plannedRestoreReadback(manifest provisionBackupManifest, index int, adapterID string) store.OperationStep {
	object := manifest.Objects[index]
	input := mustJSON(map[string]any{
		"object_ref": object.ObjectRef, "expected_size_bytes": object.SizeBytes,
		"expected_checksum": map[string]string{"algorithm": "sha256", "digest": strings.ToLower(object.Checksum)},
	})
	return store.OperationStep{
		StepID: restoreReadbackStepID(index), StepType: "storage.object.get", Status: protocolstate.StepPending,
		AdapterID: adapterID, CapabilityName: "storage.object.get", Input: input,
	}
}

func restoreReadbackStepID(index int) string {
	return restoreReadbackStepPrefix + strconv.Itoa(index)
}

func isRestoreReadback(step store.OperationStep) bool {
	return step.CapabilityName == "storage.object.get" && strings.HasPrefix(step.StepID, restoreReadbackStepPrefix)
}

func restorePlanUsesReadbacks(operation store.OperationRecord) bool {
	return slices.ContainsFunc(operation.Steps, isRestoreReadback)
}

func (w *ServerRestoreWorkflow) checkRestoreReadback(ctx context.Context, check restorePrecondition) error {
	if w.readbacks == nil {
		return errors.New("planned restore readback requires the staging broker")
	}
	if !w.restoreDispatchCompatible(check) {
		return errors.New("restore readback requires the exact compatible backup")
	}
	backup, err := w.backups.ResolveServerRestoreBackup(ctx, check.server, check.profile.StorageProfileID, check.parameters.BackupID)
	if err != nil {
		return errors.New("exact verified restore backup is no longer available")
	}
	_, _, manifest, err := validateServerRestoreBackup(w.schemas, check.server, check.parameters.BackupID, check.profile, backup)
	if err != nil {
		return err
	}
	apply := operationStep(check.operation, restoreApplyStep)
	if err := validateRestoreStreamPlan(apply, backup.Result, manifest, check.server, check.profile, check.operation); err != nil {
		return err
	}
	return validateRestoreReadbackPlan(check.step, manifest, check.profile.StorageAdapterID)
}

func validateRestoreReadbackPlan(step store.OperationStep, manifest provisionBackupManifest, adapterID string) error {
	suffix := strings.TrimPrefix(step.StepID, restoreReadbackStepPrefix)
	index, err := strconv.Atoi(suffix)
	if err != nil || index < 0 || index >= len(manifest.Objects) {
		return errors.New("restore readback does not name a planned manifest object")
	}
	planned := plannedRestoreReadback(manifest, index, adapterID)
	if step.StepID != planned.StepID || step.AdapterID != planned.AdapterID || !equalJSON(effectiveStepInput(step), planned.Input) {
		return errors.New("restore readback differs from the exact manifest object and storage adapter")
	}
	return nil
}

func (w *ServerRestoreWorkflow) stageRestoreReadback(ctx context.Context, operation store.OperationRecord, step store.OperationStep, deadline time.Time) ([]adapter.StreamTransfer, error) {
	return issueStagedReadback(ctx, w.readbacks, operation, step, deadline)
}

// issueStagedReadback opens the private staging stream for one planned,
// running storage read.
func issueStagedReadback(ctx context.Context, broker *FileServerBackupTransferBroker, operation store.OperationRecord, step store.OperationStep, deadline time.Time) ([]adapter.StreamTransfer, error) {
	if broker == nil {
		return nil, errors.New("planned restore readback requires the staging broker")
	}
	expected, err := restoreReadbackExpectationFromStep(step)
	if err != nil {
		return nil, err
	}
	issueContext, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	transfer, err := broker.IssueRestoreReadback(issueContext, operation, step.StepID, expected)
	if err != nil {
		return nil, err
	}
	return []adapter.StreamTransfer{transfer}, nil
}

func restoreReadbackExpectationFromStep(step store.OperationStep) (ServerBackupStreamExpectation, error) {
	var input struct {
		SizeBytes int64 `json:"expected_size_bytes"`
		Checksum  struct {
			Digest string `json:"digest"`
		} `json:"expected_checksum"`
	}
	if err := json.Unmarshal(effectiveStepInput(step), &input); err != nil {
		return ServerBackupStreamExpectation{}, errors.New("restore readback input is invalid")
	}
	return restoreReadbackExpectation(step.StepID, input.SizeBytes, input.Checksum.Digest), nil
}

func (*ServerRestoreWorkflow) ValidateReadOnlyStepResult(step store.OperationStep, result adapter.InvokeResult) error {
	return validateRestoreReadbackResult(step, result)
}

// validateRestoreReadbackResult requires a completed storage read to report
// the exact planned object, size and checksum. It ignores other steps.
func validateRestoreReadbackResult(step store.OperationStep, result adapter.InvokeResult) error {
	if !isRestoreReadback(step) {
		return nil
	}
	if len(result.ExternalOperationRef) != 0 {
		return errors.New("restore storage readback does not accept an external operation reference")
	}
	if result.Outcome != adapter.OutcomeCompleted {
		return nil
	}
	expected, err := restoreReadbackExpectationFromStep(step)
	if err != nil || !restoreReadbackResultMatches(effectiveStepInput(step), result.Output, expected) {
		return errors.New("restore readback result does not match the exact planned object, size and checksum")
	}
	return nil
}

func restoreReadbackExpectation(stepID string, size int64, checksum string) ServerBackupStreamExpectation {
	return ServerBackupStreamExpectation{DataSetID: stepID, SizeBytes: size, MaximumBytes: max(size, 1), SHA256: strings.ToLower(checksum)}
}

func (w *ServerRestoreWorkflow) checkRestoreStagedSources(ctx context.Context, operation store.OperationRecord, plan restorePlan) error {
	if !restorePlanUsesReadbacks(operation) {
		return nil
	}
	if w.readbacks == nil {
		return errors.New("planned restore readback requires the staging broker")
	}
	for index := range plan.manifest.Objects {
		source, err := w.openRestoreObject(ctx, operation, plan, index)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("%w: %w", errRestoreReadbackUnavailable, err)
		}
		if err := source.Close(); err != nil {
			return fmt.Errorf("%w: could not close verified restore readback", errRestoreReadbackUnavailable)
		}
	}
	return nil
}

// HandlePreconditionFailure releases the server lock when no write was
// attempted and the recorded read or stopped observation cannot be reused, when
// the unit was not confirmed down after the write, or when the restored runtime
// was never started and its plan cannot prove it or names another unit.
func (*ServerRestoreWorkflow) HandlePreconditionFailure(ctx context.Context, operation store.OperationRecord, step store.OperationStep, cause error) (Resolution, error) {
	if step.StepID == restoreStartStep && startNeverIssued(step, cause) {
		return preconditionUnmet(operation.OperationID, startWithoutRuntimeIdentity), nil
	}
	if refused, ok := refusedAfterRestoreWrite(operation.OperationID, step, cause); ok {
		return refused, nil
	}
	if !liveContext(ctx) || !isRestoreApplyCall(operation, step) || !restorePlanUsesReadbacks(operation) {
		return Resolution{State: ResolutionNeedsOperator}, nil
	}
	if step.Status != protocolstate.StepPending || step.Attempt != 0 {
		return Resolution{State: ResolutionNeedsOperator}, nil
	}
	code, message := restoreEvidenceRefusal(cause)
	if code == "" {
		return Resolution{State: ResolutionNeedsOperator}, nil
	}
	return Resolution{State: ResolutionDefinitiveError,
		Error: protocolError(code, "safety_blocked", message, operation.OperationID, false, "inspect_operation", true)}, nil
}

func restoreEvidenceRefusal(cause error) (code, message string) {
	switch {
	case errors.Is(cause, errRestoreReadbackUnavailable):
		return "core.restore.readback_unusable", "Verified staged backup bytes are unavailable. No restore write was attempted."
	case errors.Is(cause, errRestoreRuntimeUnconfirmed):
		return "core.restore.runtime_unconfirmed", "The exact target runtime is not confirmed stopped. No restore write was attempted."
	default:
		return "", ""
	}
}

func (w *ServerRestoreWorkflow) openRestoreObject(ctx context.Context, operation store.OperationRecord, plan restorePlan, index int) (io.ReadCloser, error) {
	object := plan.manifest.Objects[index]
	if !restorePlanUsesReadbacks(operation) {
		return w.backups.OpenServerRestoreBackupObject(ctx, plan.server, plan.profile.StorageProfileID, object.ObjectRef)
	}
	if w.readbacks == nil {
		return nil, errors.New("planned restore readback requires the staging broker")
	}
	return openStagedReadback(ctx, w.readbacks, operation, stagedReadback{plan.manifest, index, plan.profile.StorageAdapterID})
}

// stagedReadback names one planned manifest object and the storage adapter
// that read it.
type stagedReadback struct {
	manifest  provisionBackupManifest
	index     int
	adapterID string
}

// openStagedReadback opens the verified staged bytes of one planned object.
func openStagedReadback(ctx context.Context, broker *FileServerBackupTransferBroker, operation store.OperationRecord, planned stagedReadback) (io.ReadCloser, error) {
	step := operationStep(operation, restoreReadbackStepID(planned.index))
	if err := validateRestoreReadbackPlan(step, planned.manifest, planned.adapterID); err != nil {
		return nil, err
	}
	object := planned.manifest.Objects[planned.index]
	expected := restoreReadbackExpectation(step.StepID, object.SizeBytes, object.Checksum)
	return broker.OpenRestoreReadback(ctx, operation, step.StepID, expected)
}
