package workflow

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/capturestream"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const provisionRestoreStreamLifetime = 5 * time.Minute

// StreamTransfersForStep stages a planned backup readback, or supplies the
// exact verified backup objects to game.restore. Other steps have no streams.
func (w *ServerProvisionWorkflow) StreamTransfersForStep(ctx context.Context, operation store.OperationRecord, step store.OperationStep, deadline time.Time) ([]adapter.StreamTransfer, error) {
	if ctx == nil || operation.OperationType != "server.provision" || w.backups == nil {
		return nil, nil
	}
	if isRestoreReadback(step) {
		return issueStagedReadback(ctx, w.readbacks, operation, step, deadline)
	}
	if step.StepID != provisionRestoreStep {
		return nil, nil
	}
	source, err := w.provisionRestoreDispatch(ctx, operation, step)
	if err != nil {
		return nil, err
	}
	transfers := make([]adapter.StreamTransfer, 0, len(source.manifest.Objects))
	for index := range source.manifest.Objects {
		transfer, err := w.provisionRestoreTransfer(ctx, operation, source, index, deadline)
		if err != nil {
			for _, prepared := range transfers {
				_ = prepared.Source.Close() // nothing was sent; only the local reader is released
			}
			return nil, err
		}
		transfers = append(transfers, transfer)
	}
	return transfers, nil
}

// provisionRestoreSource is the persisted, revalidated backup a provision
// restores and the trusted profile it was planned with.
type provisionRestoreSource struct {
	server   store.LogicalServer
	profile  ServerProvisionProfile
	manifest provisionBackupManifest
}

// provisionRestoreDispatch revalidates the persisted backup and requires the
// running restore to target the created instance after a compatible check.
func (w *ServerProvisionWorkflow) provisionRestoreDispatch(ctx context.Context, operation store.OperationRecord, step store.OperationStep) (provisionRestoreSource, error) {
	if err := ctx.Err(); err != nil {
		return provisionRestoreSource{}, err
	}
	source, err := w.persistedProvisionBackup(ctx, operation, step)
	if err != nil {
		return provisionRestoreSource{}, err
	}
	created, err := provisionCreateStepOutput(operation)
	if err != nil || !provisionCompatibilitySucceeded(operation, w.schemas, source.profile) ||
		!stepBindsRef(stepField(effectiveStepInput(step), "target"), "instance_ref", created.InstanceRef) ||
		!provisionRestoreDispatched(operation, step) {
		return provisionRestoreSource{}, errors.New("restore streams require exact compatible backup and installed target bindings")
	}
	return source, nil
}

func provisionRestoreDispatched(operation store.OperationRecord, step store.OperationStep) bool {
	return stepSucceeded(operation, provisionRestoreStep) || step.Status == protocolstate.StepRunning
}

// persistedProvisionBackup decodes the backup recorded in the restore step
// and checks it again against the server and the trusted profile.
func (w *ServerProvisionWorkflow) persistedProvisionBackup(ctx context.Context, operation store.OperationRecord, restore store.OperationStep) (provisionRestoreSource, error) {
	recorded := stepField(effectiveStepInput(restore), "source_backup")
	if !isObject(recorded) {
		return provisionRestoreSource{}, errors.New("persisted restore input has no verified source backup")
	}
	stored, err := w.servers.GetLogicalServer(operation.Target.EnvironmentID, operation.Target.ServerID)
	if err != nil {
		return provisionRestoreSource{}, err
	}
	source := provisionRestoreSource{server: stored.Record}
	source.profile, err = w.profiles.ResolveServerProvision(ctx, source.server, operation.RequestSnapshot.Parameters)
	if err != nil || validateProvisionRestoreProfile(source.server, source.profile) != nil {
		return provisionRestoreSource{}, errors.New("trusted restore storage profile is unavailable")
	}
	var request provisionRequest
	if json.Unmarshal(operation.RequestSnapshot.Parameters, &request) != nil || request.RestoreBackup == "" {
		return provisionRestoreSource{}, errors.New("persisted restore request is invalid")
	}
	result, manifest, err := w.validateVerifiedProvisionBackup(source.server, request.RestoreBackup, source.profile,
		VerifiedProvisionBackup{Result: recorded, IntegrityVerified: true})
	if err != nil || !equalJSON(result, recorded) {
		return provisionRestoreSource{}, errors.New("persisted restore backup no longer satisfies its exact trusted profile")
	}
	if json.Unmarshal(manifest, &source.manifest) != nil {
		return provisionRestoreSource{}, errors.New("persisted restore manifest is invalid")
	}
	return source, nil
}

// provisionRestoreTransfer opens one backup object as a one-use stream whose
// exact size and SHA-256 are verified as the adapter reads it.
func (w *ServerProvisionWorkflow) provisionRestoreTransfer(ctx context.Context, operation store.OperationRecord, restore provisionRestoreSource, index int, deadline time.Time) (adapter.StreamTransfer, error) {
	if err := ctx.Err(); err != nil {
		return adapter.StreamTransfer{}, err
	}
	source, err := w.openProvisionBackupObject(ctx, operation, restore, index)
	if err != nil || source == nil {
		return adapter.StreamTransfer{}, errors.New("controller could not open an exact verified backup object")
	}
	reference, err := provisionRestoreReference(restore.manifest.Objects[index].SizeBytes, deadline)
	if err != nil {
		_ = source.Close() // the stream was never issued
		return adapter.StreamTransfer{}, err
	}
	object := restore.manifest.Objects[index]
	verified := &provisionVerifiedSource{source: source, maximum: object.SizeBytes, expected: strings.ToLower(object.Checksum), digest: sha256.New()}
	return adapter.StreamTransfer{Reference: reference, Source: verified, Verify: verified.Verify}, nil
}

// openProvisionBackupObject reads the verified staged copy when the plan
// recorded readbacks, and the trusted object source otherwise.
func (w *ServerProvisionWorkflow) openProvisionBackupObject(ctx context.Context, operation store.OperationRecord, restore provisionRestoreSource, index int) (io.ReadCloser, error) {
	if restorePlanUsesReadbacks(operation) {
		return openStagedReadback(ctx, w.readbacks, operation, stagedReadback{restore.manifest, index, restore.profile.BackupStorageAdapterID})
	}
	return w.backups.OpenServerProvisionBackupObject(ctx, restore.server, restore.profile.BackupStorageProfileID, restore.manifest.Objects[index].ObjectRef)
}

func provisionRestoreReference(size int64, deadline time.Time) (capturestream.Reference, error) {
	var id [32]byte
	if _, err := rand.Read(id[:]); err != nil {
		return capturestream.Reference{}, errors.New("controller could not prepare a one-use restore stream")
	}
	now := time.Now().UTC()
	expires := now.Add(provisionRestoreStreamLifetime)
	if deadline.Before(expires) {
		expires = deadline.UTC()
	}
	if !expires.After(now) {
		return capturestream.Reference{}, errors.New("restore stream deadline has expired")
	}
	return capturestream.Reference{TransferID: hex.EncodeToString(id[:]), Direction: "controller_to_adapter",
		MaximumBytes: max(size, 1), ExpiresAt: expires}, nil
}
