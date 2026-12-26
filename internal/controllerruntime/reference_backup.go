package controllerruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strings"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/releasemanifest"
	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/workflow"
)

// referenceBackupConsistency is the only consistency mode the reference
// backup supports. The workflow stops a running server before capture.
const referenceBackupConsistency = "offline"

var referenceStorageCapabilities = []referenceCapability{
	{name: "storage.object.put", inputStem: "storage:object-put", mutating: true},
	{name: "storage.object.get", inputStem: "storage:object-get"},
}

var referenceGameBackupCapabilities = []referenceCapability{
	{name: "game.data.describe", inputStem: "game:data-describe"},
	{name: "game.backup.prepare", inputStem: "game:backup-prepare", mutating: true},
	{name: "game.backup.capture", inputStem: "game:backup-capture", mutating: true},
	{name: "game.backup.validate", inputStem: "game:backup-validate"},
}

var errReferenceBackupProfile = errors.New("requested backup profile is not this server's configured reference backup profile")

const (
	backupStorageRead  = "storage.backup.read"
	backupStorageWrite = "storage.backup.write"
)

// The built-in Wasabi adapter takes its own configured storage profile ID
// and requires two opaque references before each object invocation.
type referenceBackupStorage struct {
	refs [2]config.SecretReference
	// versioned is the adapter's require_version_ids setting.
	versioned bool
}

// scopedReferences returns the configured Wasabi references limited to one
// backup storage scope, or none for storage without a Wasabi binding.
func (s *referenceBackupStorage) scopedReferences(scope string) []adapter.SecretReference {
	if s == nil {
		return nil
	}
	refs := make([]adapter.SecretReference, 0, len(s.refs))
	for _, ref := range s.refs {
		refs = append(refs, adapter.SecretReference{
			SecretRef: ref.SecretRef, Purpose: ref.Purpose, VersionRef: ref.VersionRef, PermissionScope: []string{scope},
		})
	}
	return refs
}

// requiresVersions reports whether every stored backup object must carry an
// immutable version ID. Storage without a Wasabi binding requires none.
func (s *referenceBackupStorage) requiresVersions() bool {
	return s != nil && s.versioned
}

func loadReferenceBackupStorage(runtime *Runtime, value config.Config, server config.ServerProfile) (*referenceBackupStorage, error) {
	settings := server.Lifecycle.Reference.Backup
	if settings == nil {
		return nil, nil
	}
	adapters := []referenceAdapter{
		{server.Adapters.Storage, adapter.CategoryStorage, referenceStorageCapabilities},
		{server.Adapters.Game, adapter.CategoryGame, referenceGameBackupCapabilities},
	}
	for _, required := range adapters {
		if err := validateReferenceAdapter(runtime, value, server, required); err != nil {
			return nil, err
		}
	}
	for _, profile := range value.Adapters {
		if profile.ID == server.Adapters.Storage && profile.Implementation == "wasabi" {
			return referenceWasabiBackupStorage(profile, server, settings.StorageContainer)
		}
	}
	return nil, nil
}

func validateWasabiReferenceBackups(value config.Config, profile config.AdapterProfile) error {
	for _, server := range value.Servers {
		lifecycle := server.Lifecycle.Reference
		if server.Adapters.Storage != profile.ID || lifecycle == nil || lifecycle.Backup == nil {
			continue
		}
		if _, err := referenceWasabiBackupStorage(profile, server, lifecycle.Backup.StorageContainer); err != nil {
			return fmt.Errorf("server %s lifecycle.reference.backup: %w", server.ID, err)
		}
	}
	return nil
}

func referenceWasabiBackupStorage(profile config.AdapterProfile, server config.ServerProfile, container string) (*referenceBackupStorage, error) {
	settings, ok := config.SettingsOf[*WasabiSettings](profile)
	if !ok {
		return nil, errors.New("Wasabi backup requires typed storage settings")
	}
	if settings.EnvironmentID != server.EnvironmentID || settings.Container != container ||
		settings.StorageProfileID != server.Adapters.Storage || !strings.HasPrefix(url.PathEscape(server.ID)+"/", settings.KeyPrefix) {
		return nil, errors.New("Wasabi backup storage must match the server environment, storage profile ID, container and backup key prefix")
	}
	storage := &referenceBackupStorage{refs: [2]config.SecretReference{
		profile.SecretRefs[wasabiAccessKeyIDSecret], profile.SecretRefs[wasabiSecretAccessKeySecret],
	}, versioned: settings.RequireVersionIDs}
	for _, ref := range storage.refs {
		scopes := ref.PermissionScope
		if !slices.Contains(scopes, backupStorageRead) || !slices.Contains(scopes, backupStorageWrite) {
			return nil, errors.New("configured Wasabi backup credential scope must allow both backup read and write")
		}
	}
	return storage, nil
}

// bindReferenceRelease attaches the signed release description and, when
// backup is enabled, the backup profile whose release metadata it names.
func (p *referenceProfile) bindReferenceRelease(manifest *releasemanifest.Manifest) error {
	description, err := referenceReleaseDescription(manifest, p.server.Adapters.Game, p.provision.GameReleaseID)
	if err != nil {
		return err
	}
	p.provision.GameReleaseDescription = description
	settings := p.server.Lifecycle.Reference.Backup
	if settings == nil {
		return nil
	}
	var release struct {
		Name    string `json:"game_name"`
		Version string `json:"game_version"`
	}
	if json.Unmarshal(description, &release) != nil {
		return errors.New("signed release description does not name the game and version")
	}
	backup := referenceBackupProfile(*settings, p.server, p.provision)
	backup.GameName, backup.GameVersion = release.Name, release.Version
	p.backup = &backup
	return nil
}

func referenceBackupProfile(settings config.ReferenceBackup, server config.ServerProfile, provision workflow.ServerProvisionProfile) workflow.ServerBackupProfile {
	dataSets := make([]workflow.ServerBackupDataSet, len(settings.DataSets))
	for index, dataSet := range settings.DataSets {
		dataSets[index] = workflow.ServerBackupDataSet{
			DataSetID: dataSet.DataSetID, RelativePaths: append([]string(nil), dataSet.RelativePaths...),
			Required: dataSet.Required, SupportedConsistencyModes: []string{referenceBackupConsistency},
			MaximumBytes: dataSet.MaximumBytes,
		}
	}
	checks := make([]workflow.ReadinessRequirement, len(settings.ValidationChecks))
	for index, check := range settings.ValidationChecks {
		checks[index] = workflow.ReadinessRequirement{CheckID: check.CheckID, CheckVersion: check.CheckVersion}
	}
	return workflow.ServerBackupProfile{
		ProfileID: settings.ProfileID, GameReleaseID: provision.GameReleaseID, WorldFormat: settings.WorldFormat,
		ConsistencyMode: referenceBackupConsistency, DataSets: dataSets, ValidationChecks: checks,
		StorageAdapterID: server.Adapters.Storage, StorageProfileID: server.Adapters.Storage,
		StorageContainer: settings.StorageContainer, UnitRef: provision.UnitRef,
		ReadinessCheckSetID: provision.ReadinessCheckSetID, RequiredReadinessChecks: provision.RequiredChecks,
	}
}

// ResolveServerBackup returns the configured backup profile of a server with
// recorded successful provisioning. Only that profile ID is accepted.
func (p *referenceProfiles) ResolveServerBackup(ctx context.Context, server store.LogicalServer, profileID string) (workflow.ServerBackupProfile, error) {
	profile, err := p.deployedProfile(ctx, server)
	if err != nil {
		return workflow.ServerBackupProfile{}, err
	}
	if profile.backup == nil {
		return workflow.ServerBackupProfile{}, ErrUnsupportedOperation
	}
	if profileID != profile.backup.ProfileID {
		return workflow.ServerBackupProfile{}, errReferenceBackupProfile
	}
	return *profile.backup, nil
}

// checkRecordedBackup rechecks the pinned inputs of every recorded backup
// step. A backup plan repeats capabilities, so each pin applies to all steps
// of its capability.
func (p referenceProfile) checkRecordedBackup(server store.LogicalServer, record store.OperationRecord) error {
	if p.backup == nil {
		return ErrUnsupportedOperation
	}
	pins := p.referenceBackupPins(server)
	for _, step := range record.Steps {
		if fields, pinned := pins[step.CapabilityName]; pinned && !matchesReferenceStepPin(step.Input, fields) {
			return fmt.Errorf("recorded %s input does not match the configured reference deployment", step.CapabilityName)
		}
		if step.CapabilityName == "storage.object.put" && !p.matchesBackupObjectTarget(server, step.Input) {
			return errors.New("recorded storage.object.put target does not match the configured backup storage")
		}
	}
	return nil
}

func (p referenceProfile) referenceBackupPins(server store.LogicalServer) map[string]map[string]any {
	unit := map[string]any{"unit_ref": p.provision.UnitRef}
	release := map[string]any{"release_id": p.provision.GameReleaseID}
	readiness := referenceReadinessPin(p.provision)
	readiness["instance_ref"] = server.InstanceRef
	return map[string]map[string]any{
		"hosting.instance.inspect":     {"instance_ref": server.InstanceRef},
		"execution.unit.inspect":       unit,
		"execution.unit.graceful_stop": unit,
		"execution.unit.start":         unit,
		"game.data.describe":           release,
		"game.save.request":            release,
		"game.backup.prepare":          release,
		"game.backup.capture":          release,
		"game.readiness.check":         readiness,
	}
}

type referenceBackupObject struct {
	Adapter     string `json:"adapter_id"`
	Profile     string `json:"storage_profile_id"`
	Environment string `json:"environment_id"`
	Container   string `json:"container"`
	Key         string `json:"key"`
}

func (p referenceProfile) matchesBackupObjectTarget(server store.LogicalServer, raw json.RawMessage) bool {
	var input struct {
		Target referenceBackupObject `json:"target"`
	}
	if json.Unmarshal(raw, &input) != nil {
		return false
	}
	return input.Target.matches(p.backup, server.EnvironmentID)
}

func (object referenceBackupObject) matches(profile *workflow.ServerBackupProfile, environment string) bool {
	return object.Adapter == profile.StorageAdapterID && object.Profile == profile.StorageProfileID &&
		object.Environment == environment && object.Container == profile.StorageContainer
}

// newReferenceBackupBroker builds the file-backed stream broker from
// controller.backup_staging. Without staging, server.backup stays registered
// so recovery can still project recorded backups, but no stream is issued.
func newReferenceBackupBroker(staging config.BackupStaging, configPath string) (workflow.ServerBackupTransferBroker, error) {
	if !staging.Configured() {
		return unconfiguredBackupBroker{}, nil
	}
	transfer, artifact, err := staging.Lifetimes()
	if err != nil {
		return nil, errors.New("controller.backup_staging lifetimes are invalid")
	}
	broker, err := workflow.NewFileServerBackupTransferBroker(staging.ResolvePath(configPath), staging.MaxStagingBytes, transfer, artifact)
	if err != nil {
		return nil, fmt.Errorf("controller.backup_staging: %w", err)
	}
	return broker, nil
}

var errBackupStagingUnconfigured = errors.New("controller.backup_staging is not configured")

type unconfiguredBackupBroker struct{}

func (unconfiguredBackupBroker) IssueStepStreamTransfers(context.Context, store.OperationRecord, store.OperationStep, []workflow.ServerBackupStreamExpectation, string) ([]adapter.StreamTransfer, error) {
	return nil, errBackupStagingUnconfigured
}

func (unconfiguredBackupBroker) VerifyStepStreams(context.Context, store.OperationRecord, store.OperationStep, []workflow.ServerBackupStreamExpectation) error {
	return errBackupStagingUnconfigured
}

// referenceBackupWorkflow keeps the backup definition's remaining hooks,
// including stream issue, step input resolution and lifecycle projection.
type referenceBackupWorkflow struct {
	*workflow.ServerBackupWorkflow
	guard referenceDispatchGuard
}

// SecretReferencesForStep supplies the configured Wasabi reference names only
// for the claimed storage attempt. The workflow's upload and readback
// preconditions independently check the capture and the uploaded version.
func (w referenceBackupWorkflow) SecretReferencesForStep(_ context.Context, record store.OperationRecord, step store.OperationStep) ([]adapter.SecretReference, error) {
	scope := referenceBackupStorageScope(step.CapabilityName)
	profile := w.guard.profiles.servers[record.Target.ServerID]
	if scope == "" || profile.backupStorage == nil {
		return nil, nil
	}
	if !runningReferenceBackupStep(record, step) || len(record.RequestSnapshot.SecretRefs) != 0 {
		return nil, errors.New("Wasabi backup references require the exact running step and no request-supplied references")
	}
	if !profile.matchesBackupStorageStep(record, step) {
		return nil, errors.New("Wasabi backup references require the configured storage and backup object")
	}
	return profile.backupStorage.scopedReferences(scope), nil
}

func referenceBackupStorageScope(capability string) string {
	switch capability {
	case "storage.object.put":
		return backupStorageWrite
	case "storage.object.get":
		return backupStorageRead
	default:
		return ""
	}
}

func runningReferenceBackupStep(record store.OperationRecord, step store.OperationStep) bool {
	if record.OperationType != "server.backup" || record.Status != protocolstate.OperationRunning || record.CurrentStepID == nil {
		return false
	}
	if *record.CurrentStepID != step.StepID || step.Status != protocolstate.StepRunning || step.Attempt < 1 {
		return false
	}
	return slices.ContainsFunc(record.Steps, func(planned store.OperationStep) bool {
		return reflect.DeepEqual(planned, step)
	})
}

func (p referenceProfile) matchesBackupStorageStep(record store.OperationRecord, step store.OperationStep) bool {
	if p.backup == nil || step.AdapterID != p.backup.StorageAdapterID || record.Target.EnvironmentID != p.server.EnvironmentID {
		return false
	}
	var input struct {
		Target    referenceBackupObject `json:"target"`
		ObjectRef referenceBackupObject `json:"object_ref"`
	}
	if json.Unmarshal(step.ResolvedInput, &input) != nil {
		return false
	}
	object := input.Target
	if step.CapabilityName == "storage.object.get" {
		object = input.ObjectRef
	}
	keyPrefix := url.PathEscape(p.server.ID) + "/" + url.PathEscape(record.OperationID) + "/"
	return object.matches(p.backup, p.server.EnvironmentID) && strings.HasPrefix(object.Key, keyPrefix)
}

func (w referenceBackupWorkflow) CheckPreconditions(ctx context.Context, record store.OperationRecord, step store.OperationStep) error {
	return w.guard.preconditions(ctx, record, step, w.ServerBackupWorkflow.CheckPreconditions)
}

func (w referenceBackupWorkflow) Reconcile(ctx context.Context, record store.OperationRecord, step store.OperationStep) (workflow.Resolution, error) {
	return w.guard.reconcile(ctx, record, step, w.ServerBackupWorkflow.Reconcile)
}

func (w referenceBackupWorkflow) HandlePreconditionFailure(ctx context.Context, record store.OperationRecord, step store.OperationStep, cause error) (workflow.Resolution, error) {
	return referencePreconditionFailure(ctx, record, step, cause, w.ServerBackupWorkflow.HandlePreconditionFailure)
}

// supportsOperation reports whether this server's profile admits the
// operation. Backup needs a configured backup profile, destroy needs
// allow_destroy, and restore and recover each need their own block; the other
// reference operations need only the profile.
func (p referenceProfile) supportsOperation(operationType string) bool {
	switch operationType {
	case "server.backup":
		return p.backup != nil
	case "server.destroy":
		return p.destroy != nil
	case "server.restore":
		return p.restore != nil
	case "server.recover":
		return p.recover != nil
	default:
		return true
	}
}

// anySupports reports whether at least one configured reference server
// admits the operation.
func (p *referenceProfiles) anySupports(operationType string) bool {
	for _, profile := range p.servers {
		if profile.supportsOperation(operationType) {
			return true
		}
	}
	return false
}
