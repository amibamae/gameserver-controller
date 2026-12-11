package workflow

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/capturestream"
	"github.com/amibamae/gameserver-controller/internal/inputbinding"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// ServerRestoreProfile contains controller-owned policy for restoring a
// verified backup onto the logical server's current managed instance.
type ServerRestoreProfile struct {
	ProfileID                     string
	GameReleaseID                 string
	GameAdapterID                 string
	GameVersion                   string
	GameReleaseDescription        json.RawMessage
	RequiredCompatibilityCheckIDs []string
	RequiredRestoreCheckIDs       []string
	StorageProfileID              string
	StorageAdapterID              string
	StorageVersioningEnabled      bool
	// ReadbackSecretRefs are controller-owned references for storage GET only.
	// They are resolved at dispatch and are never persisted with the plan.
	ReadbackSecretRefs []adapter.SecretReference
	// TargetDataKnownEmpty is true only when controller-owned deployment
	// metadata proves the exact target has no world data to replace.
	TargetDataKnownEmpty    bool
	UnitRef                 json.RawMessage
	ReadinessCheckSetID     string
	RequiredReadinessChecks []ReadinessRequirement
}

// ServerRestoreProfileResolver selects immutable release and storage policy
// from controller configuration, never from client-supplied adapter steps.
type ServerRestoreProfileResolver interface {
	ResolveServerRestore(context.Context, store.LogicalServer) (ServerRestoreProfile, error)
}

// ServerRestoreBackupResolver returns only a controller-verified backup and
// opens the exact immutable objects named by its manifest.
type ServerRestoreBackupResolver interface {
	ResolveServerRestoreBackup(context.Context, store.LogicalServer, string, string) (VerifiedProvisionBackup, error)
	ServerRestoreBackupObjects
}

// ServerRestoreAuthorizer checks overwrite approval against the exact request.
// Implementations must be idempotent and non-consuming because the engine can
// recheck preconditions when it retries a step after a transient failure.
type ServerRestoreAuthorizer interface {
	AuthorizeServerRestore(context.Context, string, string, store.OperationRecord, store.LogicalServer, string) error
}

type ServerRestoreWorkflow struct {
	servers      store.LifecycleOperationStore
	adapters     adapterRuntime
	schemas      schemaRuntime
	profiles     ServerRestoreProfileResolver
	backups      ServerRestoreBackupResolver
	authorizer   ServerRestoreAuthorizer
	assertionTTL time.Duration
	readbacks    *FileServerBackupTransferBroker
}

func NewServerRestoreWorkflow(servers store.LifecycleOperationStore, adapters adapterRuntime, schemas schemaRuntime,
	profiles ServerRestoreProfileResolver, backups ServerRestoreBackupResolver, authorizer ServerRestoreAuthorizer, assertionTTL time.Duration) (*ServerRestoreWorkflow, error) {
	if servers == nil || adapters == nil || schemas == nil || profiles == nil || backups == nil || authorizer == nil {
		return nil, errors.New("lifecycle store, adapter registry, schemas, trusted restore profile, verified backup resolver, and restore authorizer are required")
	}
	if assertionTTL <= 0 || assertionTTL > maxReadinessAssertionTTL {
		return nil, errors.New("readiness assertion TTL must be in the range 1ns..15m")
	}
	return &ServerRestoreWorkflow{servers: servers, adapters: adapters, schemas: schemas, profiles: profiles,
		backups: backups, authorizer: authorizer, assertionTTL: assertionTTL}, nil
}

type serverRestoreParameters struct {
	BackupID          string          `json:"backup_id"`
	ReplaceExisting   bool            `json:"replace_existing_data"`
	ApprovalID        string          `json:"approval_id"`
	StartAfterRestore bool            `json:"start_after_restore"`
	TargetInstanceRef json.RawMessage `json:"target_instance_ref"`
}

const (
	restoreInspectInstanceStep = "inspect-instance"
	restoreInspectRuntimeStep  = "inspect-runtime"
	restoreCompatibilityStep   = "check-restore-compatibility"
	restoreApplyStep           = "restore-backup"
	restoreInspectStep         = "inspect-restore"
	restoreStartStep           = "start-runtime"
	restoreVerifyRuntimeStep   = "verify-runtime"
	restoreReadinessStep       = "check-readiness"
)

type restoreGameResult struct {
	BackupID            string                   `json:"backup_id"`
	EnvironmentID       string                   `json:"environment_id"`
	SourceGenerationID  string                   `json:"source_data_generation_id"`
	Target              json.RawMessage          `json:"target"`
	TargetGenerationID  string                   `json:"target_data_generation_id"`
	RestoreExecutionRef json.RawMessage          `json:"restore_execution_ref"`
	Outcome             string                   `json:"outcome"`
	ObservedAt          string                   `json:"observed_at"`
	ValidationChecks    []restoreValidationCheck `json:"validation_checks"`
}

type restoreValidationCheck struct {
	CheckID    string `json:"check_id"`
	Result     string `json:"result"`
	ObservedAt string `json:"observed_at"`
}

// restorePlan holds the validated request, server, profile and backup that a
// restore plan is built from.
type restorePlan struct {
	operationID  string
	parameters   serverRestoreParameters
	server       store.LogicalServer
	profile      ServerRestoreProfile
	backupResult json.RawMessage
	manifestRaw  json.RawMessage
	manifest     provisionBackupManifest
}

// restoreStepRequirement pins the adapter capability one planned step uses.
type restoreStepRequirement struct {
	id, adapterID       string
	category            adapter.Category
	name, input, output string
	mutating            bool
}

// BuildPlan pins every adapter capability and exact resource before dispatch.
func (w *ServerRestoreWorkflow) BuildPlan(ctx context.Context, operation store.OperationRecord) ([]store.OperationStep, error) {
	parameters, err := w.restorePlanRequest(ctx, operation)
	if err != nil {
		return nil, err
	}
	server, err := w.restorePlanServer(operation, parameters)
	if err != nil {
		return nil, err
	}
	if err := w.authorizeRestorePlan(ctx, operation, parameters, server); err != nil {
		return nil, err
	}
	plan, err := w.resolveRestorePlan(ctx, operation.OperationID, parameters, server)
	if err != nil {
		return nil, err
	}
	version := w.schemas.ProtocolVersion()
	requirements := restorePlanRequirements(server, parameters.StartAfterRestore)
	steps := make([]store.OperationStep, 0, len(requirements))
	for _, requirement := range requirements {
		step, err := w.planRestoreStep(version, requirement, plan)
		if err != nil {
			return nil, err
		}
		steps = append(steps, step)
	}
	return w.insertRestoreReadbacks(version, plan, steps)
}

// restorePlanRequest checks the workflow, context and operation and decodes
// the request parameters.
func (w *ServerRestoreWorkflow) restorePlanRequest(ctx context.Context, operation store.OperationRecord) (serverRestoreParameters, error) {
	if ctx == nil || !w.restoreDependenciesReady() {
		return serverRestoreParameters{}, errors.New("initialized server.restore workflow and context are required")
	}
	if err := ctx.Err(); err != nil {
		return serverRestoreParameters{}, err
	}
	if !restoreOperationIdentifiesRestore(operation) {
		return serverRestoreParameters{}, errors.New("server.restore operation and loaded protocol version are required")
	}
	if !restoreOperationPlannable(operation, w.schemas.ProtocolVersion()) {
		return serverRestoreParameters{}, errors.New("server.restore operation and loaded protocol version are required")
	}
	if w.readbacks != nil && len(operation.RequestSnapshot.SecretRefs) != 0 {
		return serverRestoreParameters{}, errRestoreReadbackRequestRefs
	}
	var parameters serverRestoreParameters
	if err := json.Unmarshal(operation.RequestSnapshot.Parameters, &parameters); err != nil || parameters.BackupID == "" {
		return serverRestoreParameters{}, errors.New("decode server.restore parameters")
	}
	return parameters, nil
}

func (w *ServerRestoreWorkflow) restoreDependenciesReady() bool {
	if w == nil || w.servers == nil || w.adapters == nil || w.schemas == nil {
		return false
	}
	return w.profiles != nil && w.backups != nil && w.authorizer != nil
}

// restoreOperationIdentifiesRestore checks only the operation type fields so
// the wrong operation is refused before any protocol version lookup.
func restoreOperationIdentifiesRestore(operation store.OperationRecord) bool {
	return operation.OperationType == "server.restore" && operation.RequestSnapshot.OperationType == "server.restore"
}

// restoreOperationPlannable reports whether operation is a server.restore of
// the loaded protocol version naming a server, environment and parameters.
func restoreOperationPlannable(operation store.OperationRecord, version string) bool {
	identified := operation.ProtocolVersion == version && restoreOperationIdentifiesRestore(operation)
	return identified && operation.Target.ServerID != "" && operation.Target.EnvironmentID != "" && isObject(operation.RequestSnapshot.Parameters)
}

// restorePlanServer loads the logical server and checks it can be restored
// onto exactly the requested instance.
func (w *ServerRestoreWorkflow) restorePlanServer(operation store.OperationRecord, parameters serverRestoreParameters) (store.LogicalServer, error) {
	stored, err := w.servers.GetLogicalServer(operation.Target.EnvironmentID, operation.Target.ServerID)
	if err != nil {
		return store.LogicalServer{}, fmt.Errorf("load logical server for restore plan: %w", err)
	}
	server := stored.Record
	if !stoppedOrFailedLifecycle(server.LifecycleState) || len(server.InstanceRef) == 0 {
		return store.LogicalServer{}, errors.New("server.restore requires a stopped or failed logical server with a managed instance")
	}
	if server.NetworkProfile != "" {
		return store.LogicalServer{}, errors.New("server.restore cannot mutate a network-routed server until proxy isolation is integrated")
	}
	if restoreInstanceRequestDiffers(operation, parameters, server) {
		return store.LogicalServer{}, store.ErrLogicalServerTargetMismatch
	}
	return server, nil
}

// resolveRestorePlan resolves the trusted profile and verified backup and
// checks the approval and start policy the request depends on.
func (w *ServerRestoreWorkflow) resolveRestorePlan(ctx context.Context, operationID string, parameters serverRestoreParameters, server store.LogicalServer) (restorePlan, error) {
	profile, err := w.resolveRestorePlanProfile(ctx, server, parameters)
	if err != nil {
		return restorePlan{}, err
	}
	backup, err := w.backups.ResolveServerRestoreBackup(ctx, server, profile.StorageProfileID, parameters.BackupID)
	if err != nil {
		return restorePlan{}, fmt.Errorf("resolve verified restore backup: %w", err)
	}
	backupResult, manifestRaw, manifest, err := validateServerRestoreBackup(w.schemas, server, parameters.BackupID, profile, backup)
	if err != nil {
		return restorePlan{}, err
	}
	if parameters.ReplaceExisting && parameters.ApprovalID == "" {
		return restorePlan{}, errors.New("replace_existing_data requires an approval_id")
	}
	if parameters.StartAfterRestore && !w.restoreReadinessDeclared(server, profile) {
		return restorePlan{}, errors.New("restore start policy lacks the declared exact readiness check set")
	}
	return restorePlan{operationID: operationID, parameters: parameters, server: server, profile: profile,
		backupResult: backupResult, manifestRaw: manifestRaw, manifest: manifest}, nil
}

func (w *ServerRestoreWorkflow) resolveRestorePlanProfile(ctx context.Context, server store.LogicalServer, parameters serverRestoreParameters) (ServerRestoreProfile, error) {
	profile, err := w.profiles.ResolveServerRestore(ctx, server)
	if err != nil {
		return ServerRestoreProfile{}, fmt.Errorf("resolve trusted server restore profile: %w", err)
	}
	if err := validateServerRestoreProfile(server, profile); err != nil {
		return ServerRestoreProfile{}, err
	}
	if restoreRequiresOverwriteApproval(server, profile) && !parameters.ReplaceExisting {
		return ServerRestoreProfile{}, errors.New("restore target is not confirmed empty; replace_existing_data=true and explicit approval are required")
	}
	if err := validateServerRestoreRelease(w.schemas, server, profile); err != nil {
		return ServerRestoreProfile{}, err
	}
	return profile, nil
}

// restorePlanRequirements lists the planned steps in order; the runtime is
// started only when the request asks for it.
func restorePlanRequirements(server store.LogicalServer, start bool) []restoreStepRequirement {
	requirements := []restoreStepRequirement{
		{restoreInspectInstanceStep, adapterIDFromRef(server.InstanceRef), adapter.CategoryHosting, "hosting.instance.inspect", "hosting:instance-inspect-input", "hosting:instance-inspect-output", false},
		{restoreCompatibilityStep, server.GameAdapterID, adapter.CategoryGame, "game.compatibility.check", "game:compatibility-check-input", "game:compatibility-check-output", false},
		{restoreInspectRuntimeStep, server.ExecutionAdapterID, adapter.CategoryExecution, "execution.unit.inspect", "execution:systemd-unit-inspect-input", "execution:systemd-unit-inspect-output", false},
		{restoreApplyStep, server.GameAdapterID, adapter.CategoryGame, "game.restore", "game:restore-input", "game:restore-output", true},
		{restoreInspectStep, server.GameAdapterID, adapter.CategoryGame, "game.restore.inspect", "game:restore-inspect-input", "game:restore-output", false},
	}
	if !start {
		return requirements
	}
	return append(requirements,
		restoreStepRequirement{restoreStartStep, server.ExecutionAdapterID, adapter.CategoryExecution, "execution.unit.start", "execution:systemd-unit-start-input", "execution:systemd-unit-start-output", true},
		restoreStepRequirement{restoreVerifyRuntimeStep, server.ExecutionAdapterID, adapter.CategoryExecution, "execution.unit.inspect", "execution:systemd-unit-inspect-input", "execution:systemd-unit-inspect-output", false},
		restoreStepRequirement{restoreReadinessStep, server.GameAdapterID, adapter.CategoryGame, "game.readiness.check", "game:readiness-check-input", "game:readiness-check-output", false})
}

// planRestoreStep pins one step's capability and encodes its input. Inputs
// completed by bindings are validated only once they are resolved.
func (w *ServerRestoreWorkflow) planRestoreStep(version string, requirement restoreStepRequirement, plan restorePlan) (store.OperationStep, error) {
	capability, err := exactCapability(w.adapters, requirement.adapterID, requirement.category, requirement.name,
		"urn:gameserver-controller:"+version+":"+requirement.input, "urn:gameserver-controller:"+version+":"+requirement.output, requirement.mutating)
	if err != nil {
		return store.OperationStep{}, err
	}
	encoded, err := json.Marshal(restoreStepInput(requirement.id, plan))
	if err != nil {
		return store.OperationStep{}, fmt.Errorf("encode %s input: %w", requirement.id, err)
	}
	bindings := restoreStepBindings(requirement.id)
	if len(bindings) == 0 {
		if err := w.schemas.ValidateJSON(capability.InputSchemaURI, encoded); err != nil {
			return store.OperationStep{}, fmt.Errorf("planned %s input does not match its declared capability schema: %w", requirement.id, err)
		}
	}
	return store.OperationStep{StepID: requirement.id, StepType: capability.Name, Status: protocolstate.StepPending,
		AdapterID: requirement.adapterID, CapabilityName: capability.Name, CapabilityVersion: capability.Version, Input: encoded, InputBindings: bindings}, nil
}

// restoreStepInput is the planned input of the step with the given ID.
func restoreStepInput(stepID string, plan restorePlan) any {
	server, profile := plan.server, plan.profile
	switch stepID {
	case restoreInspectInstanceStep:
		return map[string]any{"instance_ref": server.InstanceRef}
	case restoreInspectRuntimeStep, restoreVerifyRuntimeStep, restoreStartStep:
		return map[string]any{"unit_ref": profile.UnitRef}
	case restoreCompatibilityStep:
		return map[string]any{"source_manifest": plan.manifestRaw, "target_release": profile.GameReleaseDescription, "required_check_ids": profile.RequiredCompatibilityCheckIDs}
	case restoreApplyStep:
		return restoreApplyInput(plan)
	case restoreInspectStep:
		return map[string]any{"backup_id": plan.parameters.BackupID, "target": restorePlanTarget(server), "target_data_generation_id": restoreDataGeneration(plan.operationID)}
	case restoreReadinessStep:
		return map[string]any{"server_id": server.ServerID, "environment_id": server.EnvironmentID, "instance_ref": server.InstanceRef,
			"game_release_id": profile.GameReleaseID, "readiness_check_set_id": profile.ReadinessCheckSetID, "required_checks": profile.RequiredReadinessChecks}
	}
	return nil
}

func restoreApplyInput(plan restorePlan) map[string]any {
	objects := make([]map[string]any, 0, len(plan.manifest.Objects))
	for _, object := range plan.manifest.Objects {
		objects = append(objects, map[string]any{"object_ref": object.ObjectRef})
	}
	return map[string]any{"source_backup": plan.backupResult, "target": restorePlanTarget(plan.server), "target_release_id": plan.profile.GameReleaseID,
		"target_data_generation_id": restoreDataGeneration(plan.operationID), "required_check_ids": plan.profile.RequiredRestoreCheckIDs, "object_streams": objects}
}

func restorePlanTarget(server store.LogicalServer) map[string]any {
	return map[string]any{"server_id": server.ServerID, "environment_id": server.EnvironmentID, "instance_ref": server.InstanceRef}
}

// restoreStepBindings lists the inputs a step takes from earlier outputs.
func restoreStepBindings(stepID string) []inputbinding.Binding {
	switch stepID {
	case restoreApplyStep:
		return []inputbinding.Binding{{TargetPointer: "/compatibility_result", SourceStepID: restoreCompatibilityStep, SourcePointer: ""}}
	case restoreInspectStep:
		return []inputbinding.Binding{{TargetPointer: "/restore_execution_ref", SourceStepID: restoreApplyStep, SourcePointer: "/restore_execution_ref"}}
	}
	return nil
}

func validateServerRestoreProfile(server store.LogicalServer, profile ServerRestoreProfile) error {
	if profile.ProfileID == "" || profile.GameReleaseID == "" || profile.GameAdapterID != server.GameAdapterID || profile.GameVersion == "" ||
		profile.StorageProfileID == "" || profile.StorageProfileID != server.StorageProfile || profile.StorageAdapterID == "" ||
		!isObject(profile.GameReleaseDescription) || len(profile.RequiredCompatibilityCheckIDs) == 0 || len(profile.RequiredRestoreCheckIDs) == 0 || len(profile.UnitRef) == 0 {
		return errors.New("trusted restore profile must pin target release, matching storage, runtime, compatibility, and restore policies")
	}
	if err := validateStartProfile(server, ServerStartProfile{GameReleaseID: profile.GameReleaseID, UnitRef: profile.UnitRef,
		ReadinessCheckSetID: profile.ReadinessCheckSetID, RequiredChecks: profile.RequiredReadinessChecks}); err != nil {
		return fmt.Errorf("invalid trusted restore runtime/readiness profile: %w", err)
	}
	if len(profile.RequiredCompatibilityCheckIDs) > 64 || len(profile.RequiredRestoreCheckIDs) > 64 {
		return errors.New("trusted restore check sets exceed protocol limits")
	}
	for _, ids := range [][]string{profile.RequiredCompatibilityCheckIDs, profile.RequiredRestoreCheckIDs} {
		seen := make(map[string]struct{}, len(ids))
		for _, id := range ids {
			if id == "" {
				return errors.New("trusted restore check IDs must not be empty")
			}
			if _, exists := seen[id]; exists {
				return fmt.Errorf("trusted restore check ID %q is duplicated", id)
			}
			seen[id] = struct{}{}
		}
	}
	return nil
}

func validateServerRestoreRelease(schemas schemaRuntime, server store.LogicalServer, profile ServerRestoreProfile) error {
	if schemas.ValidateJSON("urn:gameserver-controller:"+schemas.ProtocolVersion()+":game:release-describe-output", profile.GameReleaseDescription) != nil {
		return errors.New("trusted target game release metadata failed schema validation")
	}
	var release struct {
		GameAdapterID string `json:"game_adapter_id"`
		ReleaseID     string `json:"release_id"`
		GameVersion   string `json:"game_version"`
	}
	if json.Unmarshal(profile.GameReleaseDescription, &release) != nil || release.GameAdapterID != server.GameAdapterID || release.GameAdapterID != profile.GameAdapterID ||
		release.ReleaseID != profile.GameReleaseID || release.GameVersion != profile.GameVersion {
		return errors.New("trusted target release metadata does not match the configured game adapter, release, and version")
	}
	return nil
}

func validateServerRestoreBackup(schemas schemaRuntime, server store.LogicalServer, backupID string, profile ServerRestoreProfile, verified VerifiedProvisionBackup) (json.RawMessage, json.RawMessage, provisionBackupManifest, error) {
	var manifest provisionBackupManifest
	if !verified.IntegrityVerified || schemas.ValidateJSON("urn:gameserver-controller:"+schemas.ProtocolVersion()+":operations:server-backup-result", verified.Result) != nil {
		return nil, nil, manifest, errors.New("selected backup is not an integrity-verified server.backup result")
	}
	var result provisionBackupResult
	if json.Unmarshal(verified.Result, &result) != nil || result.OperationType != "server.backup" || result.Partial || len(result.FailedSteps) != 0 || len(result.UnresolvedConditions) != 0 ||
		result.OperationData.BackupID != backupID || result.OperationData.EnvironmentID != server.EnvironmentID || result.OperationData.DataGeneration == "" || len(result.OperationData.Manifest) == 0 {
		return nil, nil, manifest, errors.New("selected backup result does not bind the exact backup, environment, and source generation")
	}
	if _, err := time.Parse(time.RFC3339Nano, result.OperationData.VerifiedAt); err != nil {
		return nil, nil, manifest, errors.New("selected backup result has an invalid verification time")
	}
	if schemas.ValidateJSON("urn:gameserver-controller:"+schemas.ProtocolVersion()+":storage:backup-manifest", result.OperationData.Manifest) != nil ||
		json.Unmarshal(result.OperationData.Manifest, &manifest) != nil || manifest.BackupID != backupID || manifest.ServerID != server.ServerID || manifest.EnvironmentID != server.EnvironmentID ||
		manifest.DataGeneration != result.OperationData.DataGeneration || len(manifest.Objects) == 0 || len(manifest.Objects) > 64 {
		return nil, nil, manifest, errors.New("selected backup manifest does not bind the exact server, environment, backup, and source generation")
	}
	for _, object := range manifest.Objects {
		var ref struct {
			AdapterID        string `json:"adapter_id"`
			StorageProfileID string `json:"storage_profile_id"`
			EnvironmentID    string `json:"environment_id"`
			VersionID        string `json:"version_id"`
		}
		if schemas.ValidateJSON("urn:gameserver-controller:"+schemas.ProtocolVersion()+":storage:storage-object-reference", object.ObjectRef) != nil || json.Unmarshal(object.ObjectRef, &ref) != nil ||
			ref.AdapterID != profile.StorageAdapterID || ref.StorageProfileID != profile.StorageProfileID || ref.EnvironmentID != server.EnvironmentID || object.SizeBytes < 0 || object.ChecksumAlgorithm != "sha256" || len(object.Checksum) != sha256.Size*2 {
			return nil, nil, manifest, errors.New("selected backup has an invalid or cross-environment object reference")
		}
		if profile.StorageVersioningEnabled && ref.VersionID == "" {
			return nil, nil, manifest, errors.New("selected backup object lacks an immutable version reference")
		}
		if len(object.Checksum) != sha256.Size*2 {
			return nil, nil, manifest, errors.New("selected backup object checksum is malformed")
		}
		if _, err := hex.DecodeString(object.Checksum); err != nil {
			return nil, nil, manifest, errors.New("selected backup object checksum is not hexadecimal")
		}
	}
	return append(json.RawMessage(nil), verified.Result...), append(json.RawMessage(nil), result.OperationData.Manifest...), manifest, nil
}

func restoreDataGeneration(operationID string) string { return "restore-" + operationID }

func restoreRequiresOverwriteApproval(server store.LogicalServer, profile ServerRestoreProfile) bool {
	return server.DataGenerationStatus == "unknown" || !profile.TargetDataKnownEmpty
}

func observationIsCurrent(value string, maximumAge time.Duration, now time.Time) bool {
	observed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil || maximumAge <= 0 {
		return false
	}
	const toleratedClockSkew = 30 * time.Second
	observed = observed.UTC()
	now = now.UTC()
	return !observed.Before(now.Add(-maximumAge)) && !observed.After(now.Add(toleratedClockSkew))
}

func restoreValidationChecksCurrentAt(checks []restoreValidationCheck, observedAt string, maximumAge time.Duration) bool {
	outer, err := time.Parse(time.RFC3339Nano, observedAt)
	if err != nil || maximumAge <= 0 {
		return false
	}
	outer = outer.UTC()
	const toleratedClockSkew = 30 * time.Second
	for _, check := range checks {
		observed, err := time.Parse(time.RFC3339Nano, check.ObservedAt)
		if err != nil || observed.UTC().Before(outer.Add(-maximumAge)) || observed.UTC().After(outer.Add(toleratedClockSkew)) {
			return false
		}
	}
	return true
}

func restoreRequiredChecksPass(checks []restoreValidationCheck, required []string) bool {
	if len(required) == 0 || len(checks) != len(required) {
		return false
	}
	results := make(map[string]string, len(checks))
	for _, check := range checks {
		if _, exists := results[check.CheckID]; exists {
			return false
		}
		results[check.CheckID] = check.Result
	}
	for _, id := range required {
		if results[id] != "pass" {
			return false
		}
	}
	return true
}

// restorePrecondition is the persisted request, current server and trusted
// profile every step rule is checked against.
type restorePrecondition struct {
	operation  store.OperationRecord
	step       store.OperationStep
	parameters serverRestoreParameters
	server     store.LogicalServer
	profile    ServerRestoreProfile
}

type restorePreconditionRule func(context.Context, *ServerRestoreWorkflow, restorePrecondition) error

// restorePreconditionRules maps each planned step to the evidence it needs.
var restorePreconditionRules = map[string]restorePreconditionRule{
	restoreInspectInstanceStep: checkRestoreInspectInstance,
	restoreInspectRuntimeStep:  checkRestoreInspectRuntime,
	restoreCompatibilityStep:   checkRestoreCompatibility,
	restoreApplyStep:           checkRestoreApply,
	restoreInspectStep:         checkRestoreInspect,
	restoreStartStep:           checkRestoreStart,
	restoreVerifyRuntimeStep:   checkRestoreVerifyRuntime,
	restoreReadinessStep:       checkRestoreReadiness,
}

func (w *ServerRestoreWorkflow) CheckPreconditions(ctx context.Context, operation store.OperationRecord, step store.OperationStep) error {
	check, err := w.loadRestorePrecondition(ctx, operation, step)
	if err != nil {
		return err
	}
	if isRestoreReadback(step) {
		return w.checkRestoreReadback(ctx, check)
	}
	rule, ok := restorePreconditionRules[step.StepID]
	if !ok {
		return fmt.Errorf("unsupported server.restore step %q", step.StepID)
	}
	return rule(ctx, w, check)
}

func (w *ServerRestoreWorkflow) loadRestorePrecondition(ctx context.Context, operation store.OperationRecord, step store.OperationStep) (restorePrecondition, error) {
	parameters, err := w.restorePreconditionRequest(ctx, operation)
	if err != nil {
		return restorePrecondition{}, err
	}
	server, profile, err := w.restorePreconditionTarget(ctx, operation, parameters)
	if err != nil {
		return restorePrecondition{}, err
	}
	return restorePrecondition{operation: operation, step: step, parameters: parameters, server: server, profile: profile}, nil
}

// restorePreconditionRequest checks the context and decodes the persisted
// request.
func (w *ServerRestoreWorkflow) restorePreconditionRequest(ctx context.Context, operation store.OperationRecord) (serverRestoreParameters, error) {
	if ctx == nil || w == nil || operation.OperationType != "server.restore" || operation.ProtocolVersion != w.schemas.ProtocolVersion() {
		return serverRestoreParameters{}, errors.New("server.restore operation and context are required")
	}
	if err := ctx.Err(); err != nil {
		return serverRestoreParameters{}, err
	}
	return restoreRequest(operation, w.schemas.ProtocolVersion())
}

// restorePreconditionTarget loads the exact current server and revalidates
// the trusted profile, overwrite intent and release for it.
func (w *ServerRestoreWorkflow) restorePreconditionTarget(ctx context.Context, operation store.OperationRecord, parameters serverRestoreParameters) (store.LogicalServer, ServerRestoreProfile, error) {
	stored, err := w.servers.GetLogicalServer(operation.Target.EnvironmentID, operation.Target.ServerID)
	if err != nil {
		return store.LogicalServer{}, ServerRestoreProfile{}, err
	}
	server := stored.Record
	if len(server.InstanceRef) == 0 || restoreInstanceRequestDiffers(operation, parameters, server) {
		return store.LogicalServer{}, ServerRestoreProfile{}, store.ErrLogicalServerTargetMismatch
	}
	profile, err := w.profiles.ResolveServerRestore(ctx, server)
	if err != nil || validateServerRestoreProfile(server, profile) != nil {
		return store.LogicalServer{}, ServerRestoreProfile{}, errors.New("trusted restore profile is unavailable or invalid")
	}
	if restoreRequiresOverwriteApproval(server, profile) && !parameters.ReplaceExisting {
		return store.LogicalServer{}, ServerRestoreProfile{}, errors.New("restore target is not confirmed empty; explicit overwrite intent is required")
	}
	if err := validateServerRestoreRelease(w.schemas, server, profile); err != nil {
		return store.LogicalServer{}, ServerRestoreProfile{}, err
	}
	return server, profile, nil
}

// restoreInstanceRequestDiffers reports whether the operation target or the
// requested target instance names another instance than the server's.
func restoreInstanceRequestDiffers(operation store.OperationRecord, parameters serverRestoreParameters, server store.LogicalServer) bool {
	return instanceRefDiffers(operation.Target.InstanceRef, server.InstanceRef) || instanceRefDiffers(parameters.TargetInstanceRef, server.InstanceRef)
}

// instanceRefDiffers reports whether an optional expected reference is set
// and names another instance.
func instanceRefDiffers(expected, actual json.RawMessage) bool {
	return len(expected) > 0 && !equalJSON(expected, actual)
}

func checkRestoreInspectInstance(_ context.Context, _ *ServerRestoreWorkflow, check restorePrecondition) error {
	if !stoppedOrFailedLifecycle(check.server.LifecycleState) || !stepBindsRef(check.step.Input, "instance_ref", check.server.InstanceRef) {
		return errors.New("restore requires a stopped or failed server and exact provider inspection")
	}
	return nil
}

func checkRestoreInspectRuntime(_ context.Context, _ *ServerRestoreWorkflow, check restorePrecondition) error {
	if !stepSucceeded(check.operation, restoreInspectInstanceStep) || !stepSucceeded(check.operation, restoreCompatibilityStep) {
		return errors.New("runtime inspection requires successful provider and compatibility inspection")
	}
	if !restoreProviderConfirmed(check.operation, check.server) {
		return errors.New("runtime inspection requires the exact active or stopped provider instance")
	}
	return nil
}

func checkRestoreCompatibility(_ context.Context, _ *ServerRestoreWorkflow, check restorePrecondition) error {
	if !stepSucceeded(check.operation, restoreInspectInstanceStep) {
		return errors.New("compatibility check requires successful provider inspection")
	}
	if !restoreProviderConfirmed(check.operation, check.server) {
		return errors.New("restore compatibility check requires the exact provider instance")
	}
	return nil
}

// restoreProviderConfirmed reports whether the recorded provider inspection
// is a fresh observation of the server's exact active or stopped instance.
func restoreProviderConfirmed(operation store.OperationRecord, server store.LogicalServer) bool {
	provider, err := restoreProviderInspection(operation)
	if err != nil || !equalJSON(provider.InstanceRef, server.InstanceRef) || !restoreProviderStateUsable(provider.State) {
		return false
	}
	return observationIsFreshForStep(provider.ObservedAt, operationStep(operation, restoreInspectInstanceStep))
}

func restoreProviderStateUsable(state string) bool { return state == "active" || state == "stopped" }

// checkRestoreApply runs just before the restore call is dispatched. The
// engine checks dispatch preconditions before it records the restore step as
// running. Until that durable transition, the lifecycle projector correctly
// leaves a stopped or failed server in its existing state.
func checkRestoreApply(ctx context.Context, w *ServerRestoreWorkflow, check restorePrecondition) error {
	if !w.restoreDispatchCompatible(check) {
		return errors.New("restore dispatch requires the exact backup to pass compatibility checks")
	}
	if !w.restoreRuntimeStillStopped(check.operation, check.profile) {
		return errRestoreRuntimeUnconfirmed
	}
	if err := w.revalidateRestoreBackup(ctx, check); err != nil {
		return err
	}
	if err := w.revalidateRestoreApproval(ctx, check); err != nil {
		return err
	}
	if restorePlanUsesReadbacks(check.operation) && !w.restoreRuntimeStillStopped(check.operation, check.profile) {
		return errRestoreRuntimeUnconfirmed
	}
	return nil
}

func (w *ServerRestoreWorkflow) restoreDispatchCompatible(check restorePrecondition) bool {
	compatibility := operationStep(check.operation, restoreCompatibilityStep)
	if !restoreDispatchLifecycle(check.server.LifecycleState) || !stepSucceeded(check.operation, restoreCompatibilityStep) {
		return false
	}
	return restoreCompatible(check.operation, w.schemas, check.profile, check.parameters.BackupID, check.server.EnvironmentID) &&
		observationIsFreshForStep(stepFieldString(compatibility.Output, "observed_at"), compatibility)
}

func restoreDispatchLifecycle(state protocolstate.ServerState) bool {
	return stoppedOrFailedLifecycle(state) || state == protocolstate.ServerRestoring
}

func (w *ServerRestoreWorkflow) restoreRuntimeStillStopped(operation store.OperationRecord, profile ServerRestoreProfile) bool {
	unit, err := restoreRuntimeInspection(operation, restoreInspectRuntimeStep)
	if err != nil || (unit.State != "stopped" && unit.State != "absent") || !equalJSON(unit.UnitRef, profile.UnitRef) {
		return false
	}
	return observationIsCurrent(unit.ObservedAt, w.assertionTTL, time.Now().UTC())
}

// revalidateRestoreBackup confirms the exact verified backup is still
// available and still matches the immutable planned streams.
func (w *ServerRestoreWorkflow) revalidateRestoreBackup(ctx context.Context, check restorePrecondition) error {
	backup, err := w.backups.ResolveServerRestoreBackup(ctx, check.server, check.profile.StorageProfileID, check.parameters.BackupID)
	if err != nil {
		return errors.New("exact verified restore backup is no longer available")
	}
	_, _, manifest, err := validateServerRestoreBackup(w.schemas, check.server, check.parameters.BackupID, check.profile, backup)
	if err != nil {
		return err
	}
	if err := validateRestoreStreamPlan(check.step, backup.Result, manifest, check.server, check.profile, check.operation); err != nil {
		return err
	}
	return w.checkRestoreStagedSources(ctx, check.operation, restorePlan{server: check.server, profile: check.profile, manifest: manifest})
}

// authorizeRestorePlan refuses an overwrite restore whose approval does not
// match the exact server, its current instance and data generation, and the
// backup, before any adapter call. The operation has no steps yet, so the
// check does not bind the approval; the apply step binds it.
func (w *ServerRestoreWorkflow) authorizeRestorePlan(ctx context.Context, operation store.OperationRecord, parameters serverRestoreParameters, server store.LogicalServer) error {
	if !parameters.ReplaceExisting {
		return nil
	}
	if err := w.authorizer.AuthorizeServerRestore(ctx, operation.ActorID, parameters.ApprovalID, operation, server, parameters.BackupID); err != nil {
		return fmt.Errorf("authorize exact server.restore request: %w", err)
	}
	return nil
}

// revalidateRestoreApproval rechecks overwrite approval when it was asked for.
func (w *ServerRestoreWorkflow) revalidateRestoreApproval(ctx context.Context, check restorePrecondition) error {
	if !check.parameters.ReplaceExisting {
		return nil
	}
	if check.parameters.ApprovalID == "" {
		return errors.New("replace_existing_data requires an approval_id")
	}
	if err := w.authorizer.AuthorizeServerRestore(ctx, check.operation.ActorID, check.parameters.ApprovalID, check.operation, check.server, check.parameters.BackupID); err != nil {
		return fmt.Errorf("revalidate exact server.restore approval: %w", err)
	}
	return nil
}

func checkRestoreInspect(_ context.Context, w *ServerRestoreWorkflow, check restorePrecondition) error {
	if !stepSucceeded(check.operation, restoreApplyStep) || !restoreApplySucceeded(check.operation, w.schemas, check.parameters.BackupID, check.server) {
		return errors.New("restore inspection requires an exact completed restore call")
	}
	return nil
}

func checkRestoreStart(_ context.Context, w *ServerRestoreWorkflow, check restorePrecondition) error {
	if !check.parameters.StartAfterRestore || check.server.LifecycleState != protocolstate.ServerRestoring ||
		!restoreInspectionSucceeded(check.operation, w.schemas, check.parameters.BackupID, check.server) {
		return errors.New("runtime start requires an explicitly requested and verified restore")
	}
	if !w.restoreReadinessDeclared(check.server, check.profile) {
		return errors.New("runtime start requires the current trusted readiness policy")
	}
	return nil
}

// restoreReadinessDeclared reports whether the game adapter declares the
// profile's exact readiness check set for the server's environment.
func (w *ServerRestoreWorkflow) restoreReadinessDeclared(server store.LogicalServer, profile ServerRestoreProfile) bool {
	descriptor, err := w.adapters.Descriptor(server.GameAdapterID)
	if err != nil {
		return false
	}
	return verifyReadinessSetDeclared(descriptor, server.EnvironmentID, ServerStartProfile{GameReleaseID: profile.GameReleaseID,
		ReadinessCheckSetID: profile.ReadinessCheckSetID, RequiredChecks: profile.RequiredReadinessChecks}) == nil
}

func checkRestoreVerifyRuntime(_ context.Context, _ *ServerRestoreWorkflow, check restorePrecondition) error {
	if !restoreStartConfirmed(operationStep(check.operation, restoreStartStep), check.profile.UnitRef) {
		return errors.New("runtime verification requires a completed start of the exact unit")
	}
	return nil
}

// restoreStartConfirmed reports whether the start step completed and left
// the exact unit running.
func restoreStartConfirmed(start store.OperationStep, unitRef json.RawMessage) bool {
	var started struct {
		UnitRef json.RawMessage `json:"unit_ref"`
		Outcome string          `json:"outcome"`
		State   string          `json:"state"`
	}
	if start.Status != protocolstate.StepSucceeded || json.Unmarshal(start.Output, &started) != nil {
		return false
	}
	return started.Outcome == "completed" && started.State == "running" && equalJSON(started.UnitRef, unitRef)
}

func checkRestoreReadiness(_ context.Context, _ *ServerRestoreWorkflow, check restorePrecondition) error {
	unit, err := restoreRuntimeInspection(check.operation, restoreVerifyRuntimeStep)
	if err != nil || unit.State != "running" || !equalJSON(unit.UnitRef, check.profile.UnitRef) {
		return errors.New("readiness check requires the exact runtime to be confirmed running")
	}
	return nil
}

func restoreRequest(operation store.OperationRecord, version string) (serverRestoreParameters, error) {
	var parameters serverRestoreParameters
	if operation.OperationType != "server.restore" || operation.ProtocolVersion != version || operation.RequestSnapshot.OperationType != "server.restore" ||
		json.Unmarshal(operation.RequestSnapshot.Parameters, &parameters) != nil || parameters.BackupID == "" {
		return parameters, errors.New("persisted server.restore request is invalid")
	}
	return parameters, nil
}

type restoreProviderState struct {
	InstanceRef json.RawMessage `json:"instance_ref"`
	State       string          `json:"state"`
	ObservedAt  string          `json:"observed_at"`
}
type restoreUnitState struct {
	UnitRef    json.RawMessage `json:"unit_ref"`
	State      string          `json:"state"`
	ObservedAt string          `json:"observed_at"`
}

func stepFieldString(raw json.RawMessage, key string) string {
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil {
		return ""
	}
	var value string
	_ = json.Unmarshal(object[key], &value)
	return value
}

func restoreProviderInspection(operation store.OperationRecord) (restoreProviderState, error) {
	var output restoreProviderState
	step := operationStep(operation, restoreInspectInstanceStep)
	if step.Status != protocolstate.StepSucceeded || json.Unmarshal(step.Output, &output) != nil {
		return output, errors.New("provider inspection is missing")
	}
	return output, nil
}
func restoreRuntimeInspection(operation store.OperationRecord, id string) (restoreUnitState, error) {
	var output restoreUnitState
	step := operationStep(operation, id)
	if step.Status != protocolstate.StepSucceeded || json.Unmarshal(step.Output, &output) != nil {
		return output, errors.New("runtime inspection is missing")
	}
	return output, nil
}

func restoreCompatible(operation store.OperationRecord, schemas schemaRuntime, profile ServerRestoreProfile, backupID, environmentID string) bool {
	step := operationStep(operation, restoreCompatibilityStep)
	if step.Status != protocolstate.StepSucceeded || schemas.ValidateJSON("urn:gameserver-controller:"+schemas.ProtocolVersion()+":game:compatibility-check-output", step.Output) != nil {
		return false
	}
	var planned struct {
		Manifest struct {
			BackupID         string `json:"backup_id"`
			EnvironmentID    string `json:"environment_id"`
			DataGenerationID string `json:"data_generation_id"`
			Game             struct {
				AdapterID string `json:"adapter_id"`
				Version   string `json:"version"`
			} `json:"game"`
		} `json:"source_manifest"`
		Release struct {
			GameAdapterID string `json:"game_adapter_id"`
			ReleaseID     string `json:"release_id"`
			GameVersion   string `json:"game_version"`
		} `json:"target_release"`
		Required []string `json:"required_check_ids"`
	}
	if json.Unmarshal(step.Input, &planned) != nil || planned.Manifest.BackupID != backupID || planned.Manifest.EnvironmentID != environmentID ||
		planned.Manifest.DataGenerationID == "" || planned.Manifest.Game.AdapterID == "" || planned.Manifest.Game.Version == "" ||
		planned.Release.GameAdapterID != profile.GameAdapterID || planned.Release.ReleaseID != profile.GameReleaseID || planned.Release.GameVersion != profile.GameVersion ||
		!sameStringSlice(planned.Required, profile.RequiredCompatibilityCheckIDs) {
		return false
	}
	var output struct {
		BackupID          string `json:"backup_id"`
		EnvironmentID     string `json:"environment_id"`
		DataGenerationID  string `json:"data_generation_id"`
		SourceAdapterID   string `json:"source_game_adapter_id"`
		SourceVersion     string `json:"source_game_version"`
		TargetAdapterID   string `json:"target_game_adapter_id"`
		TargetReleaseID   string `json:"target_release_id"`
		TargetGameVersion string `json:"target_game_version"`
		Status            string `json:"compatibility_status"`
		CheckResults      []struct {
			CheckID string `json:"check_id"`
			Version string `json:"check_version"`
			Result  string `json:"result"`
		} `json:"check_results"`
	}
	if json.Unmarshal(step.Output, &output) != nil || output.BackupID != backupID || output.EnvironmentID != environmentID ||
		output.DataGenerationID != planned.Manifest.DataGenerationID || output.SourceAdapterID != planned.Manifest.Game.AdapterID || output.SourceVersion != planned.Manifest.Game.Version || output.TargetAdapterID != profile.GameAdapterID ||
		output.TargetReleaseID != profile.GameReleaseID || output.TargetGameVersion != profile.GameVersion || output.Status != "compatible" || len(output.CheckResults) != len(profile.RequiredCompatibilityCheckIDs) {
		return false
	}
	results := make(map[string]string, len(output.CheckResults))
	for _, item := range output.CheckResults {
		if _, ok := results[item.CheckID]; ok || item.Version == "" {
			return false
		}
		results[item.CheckID] = item.Result
	}
	for _, id := range profile.RequiredCompatibilityCheckIDs {
		if results[id] != "compatible" {
			return false
		}
	}
	return true
}

func restoreApplySucceeded(operation store.OperationRecord, schemas schemaRuntime, backupID string, server store.LogicalServer) bool {
	step := operationStep(operation, restoreApplyStep)
	if step.Status != protocolstate.StepSucceeded || schemas.ValidateJSON("urn:gameserver-controller:"+schemas.ProtocolVersion()+":game:restore-output", step.Output) != nil {
		return false
	}
	var output restoreGameResult
	if json.Unmarshal(step.Output, &output) != nil || output.BackupID != backupID || output.EnvironmentID != server.EnvironmentID || output.Outcome != "restored" ||
		output.TargetGenerationID != restoreDataGeneration(operation.OperationID) || !restoreTargetMatches(stepField(step.Input, "target"), server) ||
		!equalJSON(stepField(step.Input, "target"), output.Target) ||
		!validateRestoreExecutionRef(schemas, output.RestoreExecutionRef, server.GameAdapterID, server.EnvironmentID) {
		return false
	}
	if !observationIsFreshForStep(output.ObservedAt, step) || !restoreValidationChecksCurrentAt(output.ValidationChecks, output.ObservedAt, maxReadinessAssertionTTL) {
		return false
	}
	var source struct {
		OperationData struct {
			DataGenerationID string `json:"data_generation_id"`
		} `json:"operation_data"`
	}
	if json.Unmarshal(stepField(step.Input, "source_backup"), &source) != nil || output.SourceGenerationID == "" || output.SourceGenerationID != source.OperationData.DataGenerationID {
		return false
	}
	return true
}

func restoreInspectionSucceeded(operation store.OperationRecord, schemas schemaRuntime, backupID string, server store.LogicalServer) bool {
	step := operationStep(operation, restoreInspectStep)
	if step.Status != protocolstate.StepSucceeded || schemas.ValidateJSON("urn:gameserver-controller:"+schemas.ProtocolVersion()+":game:restore-output", step.Output) != nil {
		return false
	}
	var output restoreGameResult
	apply := operationStep(operation, restoreApplyStep)
	var applied restoreGameResult
	if json.Unmarshal(step.Output, &output) != nil || output.BackupID != backupID || output.EnvironmentID != server.EnvironmentID || output.Outcome != "restored" ||
		output.TargetGenerationID != restoreDataGeneration(operation.OperationID) || !restoreTargetMatches(stepField(apply.Input, "target"), server) ||
		!equalJSON(stepField(apply.Input, "target"), output.Target) ||
		!equalJSON(output.RestoreExecutionRef, stepField(apply.Output, "restore_execution_ref")) ||
		json.Unmarshal(apply.Output, &applied) != nil || output.SourceGenerationID == "" || output.SourceGenerationID != applied.SourceGenerationID {
		return false
	}
	if !observationIsFreshForStep(output.ObservedAt, step) || !restoreValidationChecksCurrentAt(output.ValidationChecks, output.ObservedAt, maxReadinessAssertionTTL) {
		return false
	}
	for _, item := range output.ValidationChecks {
		if item.Result != "pass" {
			return false
		}
	}
	return restoreRequiredChecksPass(output.ValidationChecks, restoreRequiredChecks(operation))
}

func restoreRequiredChecks(operation store.OperationRecord) []string {
	var input struct {
		Required []string `json:"required_check_ids"`
	}
	_ = json.Unmarshal(operationStep(operation, restoreApplyStep).ResolvedInput, &input)
	if len(input.Required) == 0 {
		_ = json.Unmarshal(operationStep(operation, restoreApplyStep).Input, &input)
	}
	return input.Required
}

func (w *ServerRestoreWorkflow) StreamTransfersForStep(ctx context.Context, operation store.OperationRecord, step store.OperationStep, deadline time.Time) ([]adapter.StreamTransfer, error) {
	if ctx == nil || w == nil || operation.OperationType != "server.restore" {
		return nil, nil
	}
	if isRestoreReadback(step) {
		return w.stageRestoreReadback(ctx, operation, step, deadline)
	}
	if step.StepID != restoreApplyStep {
		return nil, nil
	}
	return w.restoreApplyStreams(ctx, operation, step, deadline)
}

func (w *ServerRestoreWorkflow) restoreApplyStreams(ctx context.Context, operation store.OperationRecord, step store.OperationStep, deadline time.Time) ([]adapter.StreamTransfer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	stored, err := w.servers.GetLogicalServer(operation.Target.EnvironmentID, operation.Target.ServerID)
	if err != nil {
		return nil, err
	}
	parameters, err := restoreRequest(operation, w.schemas.ProtocolVersion())
	if err != nil {
		return nil, err
	}
	profile, err := w.profiles.ResolveServerRestore(ctx, stored.Record)
	if err != nil || validateServerRestoreProfile(stored.Record, profile) != nil {
		return nil, errors.New("trusted restore profile is unavailable")
	}
	verified, err := w.backups.ResolveServerRestoreBackup(ctx, stored.Record, profile.StorageProfileID, parameters.BackupID)
	if err != nil {
		return nil, err
	}
	_, _, manifest, err := validateServerRestoreBackup(w.schemas, stored.Record, parameters.BackupID, profile, verified)
	if err != nil {
		return nil, err
	}
	if !restoreCompatible(operation, w.schemas, profile, parameters.BackupID, stored.Record.EnvironmentID) {
		return nil, errors.New("restore streams require a compatible exact backup")
	}
	if err := validateRestoreStreamPlan(step, verified.Result, manifest, stored.Record, profile, operation); err != nil {
		return nil, err
	}
	return w.openRestoreStreams(ctx, operation, restorePlan{server: stored.Record, profile: profile, manifest: manifest}, deadline)
}

func (w *ServerRestoreWorkflow) openRestoreStreams(ctx context.Context, operation store.OperationRecord, plan restorePlan, deadline time.Time) ([]adapter.StreamTransfer, error) {
	transfers := make([]adapter.StreamTransfer, 0, len(plan.manifest.Objects))
	for index, object := range plan.manifest.Objects {
		source, err := w.openRestoreObject(ctx, operation, plan, index)
		if err != nil || source == nil {
			closeAllStreamEnds(transfers)
			return nil, errors.New("could not open exact verified backup object")
		}
		var nonce [32]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			closeAbandoned(source)
			closeAllStreamEnds(transfers)
			return nil, errors.New("could not create one-use restore transfer")
		}
		expires := time.Now().UTC().Add(5 * time.Minute)
		if deadline.Before(expires) {
			expires = deadline.UTC()
		}
		if !expires.After(time.Now()) {
			closeAbandoned(source)
			closeAllStreamEnds(transfers)
			return nil, errors.New("restore stream deadline expired")
		}
		maximum := object.SizeBytes
		if maximum == 0 {
			maximum = 1
		}
		verifiedSource := &provisionVerifiedSource{source: source, maximum: object.SizeBytes, expected: strings.ToLower(object.Checksum), digest: sha256.New()}
		transfers = append(transfers, adapter.StreamTransfer{Reference: capturestream.Reference{TransferID: hex.EncodeToString(nonce[:]), Direction: "controller_to_adapter", MaximumBytes: maximum, ExpiresAt: expires}, Source: verifiedSource, Verify: verifiedSource.Verify})
	}
	if restorePlanUsesReadbacks(operation) && !w.restoreRuntimeStillStopped(operation, plan.profile) {
		closeAllStreamEnds(transfers)
		return nil, errRestoreRuntimeUnconfirmed
	}
	return transfers, nil
}

func validateRestoreStreamPlan(step store.OperationStep, verifiedResult json.RawMessage, manifest provisionBackupManifest, server store.LogicalServer, profile ServerRestoreProfile, operation store.OperationRecord) error {
	var planned struct {
		SourceBackup     json.RawMessage `json:"source_backup"`
		Target           json.RawMessage `json:"target"`
		TargetReleaseID  string          `json:"target_release_id"`
		TargetGeneration string          `json:"target_data_generation_id"`
		ObjectStreams    []struct {
			ObjectRef json.RawMessage `json:"object_ref"`
		} `json:"object_streams"`
	}
	if json.Unmarshal(effectiveStepInput(step), &planned) != nil || !equalJSON(planned.SourceBackup, verifiedResult) ||
		!restoreTargetMatches(planned.Target, server) || planned.TargetReleaseID != profile.GameReleaseID ||
		planned.TargetGeneration != restoreDataGeneration(operation.OperationID) || len(planned.ObjectStreams) != len(manifest.Objects) {
		return errors.New("restore streams no longer match the immutable validated plan")
	}
	for i, object := range manifest.Objects {
		if !equalJSON(planned.ObjectStreams[i].ObjectRef, object.ObjectRef) {
			return errors.New("restore stream object order or reference differs from the validated plan")
		}
	}
	return nil
}

func restoreTargetMatches(raw json.RawMessage, server store.LogicalServer) bool {
	var target struct {
		ServerID      string          `json:"server_id"`
		EnvironmentID string          `json:"environment_id"`
		InstanceRef   json.RawMessage `json:"instance_ref"`
	}
	return json.Unmarshal(raw, &target) == nil && target.ServerID == server.ServerID && target.EnvironmentID == server.EnvironmentID &&
		equalJSON(target.InstanceRef, server.InstanceRef)
}

func validateRestoreExecutionRef(schemas schemaRuntime, raw json.RawMessage, adapterID, environmentID string) bool {
	if !isObject(raw) || schemas.ValidateJSON("urn:gameserver-controller:"+schemas.ProtocolVersion()+":common:external-resource-ref", raw) != nil {
		return false
	}
	ref, ok := decodeProvisionRef(raw)
	return ok && ref.AdapterID == adapterID && ref.EnvironmentID == environmentID && ref.ResourceKind == "restore-execution"
}

// Reconcile can retry a read-only fetch. A restore write requires proof
// from the exact execution it started before it can continue.
func (w *ServerRestoreWorkflow) Reconcile(ctx context.Context, operation store.OperationRecord, step store.OperationStep) (Resolution, error) {
	if liveContext(ctx) && w != nil && operation.OperationType == "server.restore" && isRestoreReadback(step) {
		return Resolution{State: ResolutionSafeToRetry}, nil
	}
	return w.reconcileRestoreExecution(ctx, operation, step), nil
}

func (w *ServerRestoreWorkflow) reconcileRestoreExecution(ctx context.Context, operation store.OperationRecord, step store.OperationStep) Resolution {
	if !w.trustedRestoreExecution(ctx, operation, step) {
		return Resolution{State: ResolutionNeedsOperator}
	}
	needsOperator := Resolution{State: ResolutionNeedsOperator, ExternalOperationRef: step.ExternalOperationRef}
	capability, err := exactCapability(w.adapters, step.AdapterID, adapter.CategoryGame, "game.restore.inspect",
		"urn:gameserver-controller:"+w.schemas.ProtocolVersion()+":game:restore-inspect-input", "urn:gameserver-controller:"+w.schemas.ProtocolVersion()+":game:restore-output", false)
	if err != nil {
		return needsOperator
	}
	planned, ok := decodeRestoreReconcilePlan(step)
	if !ok || !w.restorePlanStillTargets(operation, planned) {
		return needsOperator
	}
	response, ok := w.inspectRestoreExecution(ctx, operation, step, capability, planned)
	if !ok {
		return needsOperator
	}
	var output restoreGameResult
	if json.Unmarshal(response.Result.Output, &output) != nil || !w.restoreInspectionBound(output, planned, operation, step) {
		return needsOperator
	}
	return restoreReconcileOutcome(operation, output, response.Result.Output, needsOperator)
}

// trustedRestoreExecution reports whether step is an exact restore call
// whose recorded execution reference may be sent to the adapter.
func (w *ServerRestoreWorkflow) trustedRestoreExecution(ctx context.Context, operation store.OperationRecord, step store.OperationStep) bool {
	if ctx == nil || w == nil || !isRestoreApplyCall(operation, step) || len(step.ExternalOperationRef) == 0 {
		return false
	}
	if !validateRestoreExecutionRef(w.schemas, step.ExternalOperationRef, step.AdapterID, operation.Target.EnvironmentID) {
		return false
	}
	outputRef := stepField(step.Output, "restore_execution_ref")
	if len(outputRef) == 0 {
		return true
	}
	return validateRestoreExecutionRef(w.schemas, outputRef, step.AdapterID, operation.Target.EnvironmentID) && equalJSON(outputRef, step.ExternalOperationRef)
}

func isRestoreApplyCall(operation store.OperationRecord, step store.OperationStep) bool {
	return operation.OperationType == "server.restore" && step.StepID == restoreApplyStep && step.CapabilityName == "game.restore"
}

// restoreReconcilePlan is the part of the planned restore call that its
// inspection must confirm.
type restoreReconcilePlan struct {
	Target            json.RawMessage
	TargetGeneration  string
	BackupID          string
	SourceEnvironment string
	SourceGeneration  string
}

func decodeRestoreReconcilePlan(step store.OperationStep) (restoreReconcilePlan, bool) {
	var planned struct {
		SourceBackup     json.RawMessage `json:"source_backup"`
		Target           json.RawMessage `json:"target"`
		TargetGeneration string          `json:"target_data_generation_id"`
	}
	if json.Unmarshal(effectiveStepInput(step), &planned) != nil {
		return restoreReconcilePlan{}, false
	}
	var source struct {
		OperationData struct {
			BackupID         string `json:"backup_id"`
			EnvironmentID    string `json:"environment_id"`
			DataGenerationID string `json:"data_generation_id"`
		} `json:"operation_data"`
	}
	if json.Unmarshal(planned.SourceBackup, &source) != nil {
		return restoreReconcilePlan{}, false
	}
	return restoreReconcilePlan{Target: planned.Target, TargetGeneration: planned.TargetGeneration, BackupID: source.OperationData.BackupID,
		SourceEnvironment: source.OperationData.EnvironmentID, SourceGeneration: source.OperationData.DataGenerationID}, true
}

// restorePlanStillTargets reports whether the plan still names the server's
// current target, this operation's new generation and a complete source.
func (w *ServerRestoreWorkflow) restorePlanStillTargets(operation store.OperationRecord, planned restoreReconcilePlan) bool {
	stored, err := w.servers.GetLogicalServer(operation.Target.EnvironmentID, operation.Target.ServerID)
	if err != nil || !restoreTargetMatches(planned.Target, stored.Record) || planned.TargetGeneration != restoreDataGeneration(operation.OperationID) {
		return false
	}
	return planned.BackupID != "" && planned.SourceEnvironment == operation.Target.EnvironmentID && planned.SourceGeneration != ""
}

// inspectRestoreExecution asks the game adapter for the exact execution's
// result and accepts only a completed, schema-valid answer.
func (w *ServerRestoreWorkflow) inspectRestoreExecution(ctx context.Context, operation store.OperationRecord, step store.OperationStep,
	capability adapter.Capability, planned restoreReconcilePlan) (adapter.InvokeResponse, bool) {
	inspectInput, err := json.Marshal(map[string]any{"backup_id": planned.BackupID, "target": planned.Target,
		"target_data_generation_id": planned.TargetGeneration, "restore_execution_ref": step.ExternalOperationRef})
	if err != nil {
		// Unreachable: both raw values were decoded or schema-validated above.
		return adapter.InvokeResponse{}, false
	}
	response, err := w.invoke(ctx, operation, step, capability, inspectInput, "restore-reconcile")
	if err != nil || response.Result.Outcome != adapter.OutcomeCompleted || w.schemas.ValidateJSON(capability.OutputSchemaURI, response.Result.Output) != nil {
		return adapter.InvokeResponse{}, false
	}
	return response, true
}

// restoreInspectionBound reports whether the inspection describes the exact
// planned restore, execution and a current observation.
func (w *ServerRestoreWorkflow) restoreInspectionBound(output restoreGameResult, planned restoreReconcilePlan, operation store.OperationRecord, step store.OperationStep) bool {
	return restoreInspectionSourceMatches(output, planned, operation.Target.EnvironmentID) &&
		restoreInspectionTargetMatches(output, planned, step.ExternalOperationRef) &&
		w.restoreInspectionCurrent(output)
}

func restoreInspectionSourceMatches(output restoreGameResult, planned restoreReconcilePlan, environmentID string) bool {
	return output.BackupID == planned.BackupID && output.EnvironmentID == environmentID && output.SourceGenerationID == planned.SourceGeneration
}

func restoreInspectionTargetMatches(output restoreGameResult, planned restoreReconcilePlan, executionRef json.RawMessage) bool {
	return output.TargetGenerationID == planned.TargetGeneration && equalJSON(output.Target, planned.Target) && equalJSON(output.RestoreExecutionRef, executionRef)
}

func (w *ServerRestoreWorkflow) restoreInspectionCurrent(output restoreGameResult) bool {
	return observationIsCurrent(output.ObservedAt, w.assertionTTL, time.Now().UTC()) &&
		restoreValidationChecksCurrentAt(output.ValidationChecks, output.ObservedAt, w.assertionTTL)
}

// restoreReconcileOutcome maps a bound inspection's outcome to a resolution.
func restoreReconcileOutcome(operation store.OperationRecord, output restoreGameResult, raw json.RawMessage, needsOperator Resolution) Resolution {
	switch output.Outcome {
	case "restored":
		if !restoreRequiredChecksPass(output.ValidationChecks, restoreRequiredChecks(operation)) {
			return needsOperator
		}
		return Resolution{State: ResolutionCompleted, Output: raw, ExternalOperationRef: needsOperator.ExternalOperationRef}
	case "rejected":
		return Resolution{State: ResolutionDefinitiveError, Error: protocolError("core.restore.rejected", "provider_failure", "The exact restore execution was confirmed rejected.", operation.OperationID, false, "operator_review", false), ExternalOperationRef: needsOperator.ExternalOperationRef}
	default:
		return needsOperator
	}
}

func (w *ServerRestoreWorkflow) invoke(ctx context.Context, operation store.OperationRecord, step store.OperationStep, capability adapter.Capability, input json.RawMessage, label string) (adapter.InvokeResponse, error) {
	deadline := time.Now().UTC().Add(15 * time.Second)
	requestID := startReconcileRequestID(operation.OperationID, step.StepID, step.Attempt)
	correlationID := operation.CorrelationID
	if correlationID == "" {
		correlationID = operation.OperationID
	}
	request := adapter.InvokeRequest{JSONRPC: "2.0", ID: requestID, Method: "adapter.invoke", Params: adapter.InvokeParams{ProtocolVersion: operation.ProtocolVersion, Capability: capability.Name,
		RequestContext: adapter.RequestContext{RequestID: requestID, CorrelationID: correlationID, OperationID: operation.OperationID, StepID: step.StepID,
			ServerID: operation.Target.ServerID, EnvironmentID: operation.Target.EnvironmentID, Deadline: deadline}, Input: input}}
	callCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	response, err := w.adapters.Invoke(callCtx, step.AdapterID, request)
	if err != nil || response.JSONRPC != "2.0" || response.ID != requestID {
		return adapter.InvokeResponse{}, errors.New(label + " adapter invocation failed")
	}
	return response, nil
}

func (w *ServerRestoreWorkflow) ValidateCompletion(ctx context.Context, operation store.OperationRecord) error {
	if ctx == nil || operation.OperationType != "server.restore" {
		return errors.New("server.restore completion requires an operation and context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	parameters, err := restoreRequest(operation, w.schemas.ProtocolVersion())
	if err != nil {
		return err
	}
	server, err := w.servers.GetLogicalServer(operation.Target.EnvironmentID, operation.Target.ServerID)
	if err != nil {
		return err
	}
	profile, err := w.profiles.ResolveServerRestore(ctx, server.Record)
	if err != nil || validateServerRestoreProfile(server.Record, profile) != nil {
		return errors.New("trusted restore profile is unavailable")
	}
	if !restoreApplySucceeded(operation, w.schemas, parameters.BackupID, server.Record) || !restoreInspectionSucceeded(operation, w.schemas, parameters.BackupID, server.Record) {
		return errors.New("server.restore exact backup, target generation, or game validation postconditions were not confirmed")
	}
	if parameters.StartAfterRestore {
		start := operationStep(operation, restoreStartStep)
		verify, err := restoreRuntimeInspection(operation, restoreVerifyRuntimeStep)
		if start.Status != protocolstate.StepSucceeded || err != nil || verify.State != "running" || !equalJSON(verify.UnitRef, profile.UnitRef) {
			return errors.New("server.restore runtime start was not confirmed on the exact unit")
		}
		_, err = BuildReadinessAssertion(w.schemas, operation, server.Record, restoreReadinessStep, w.assertionTTL)
		if err != nil {
			return err
		}
	}
	return nil
}

func (w *ServerRestoreWorkflow) BuildSuccessResult(ctx context.Context, operation store.OperationRecord) (json.RawMessage, error) {
	if err := w.ValidateCompletion(ctx, operation); err != nil {
		return nil, err
	}
	parameters, _ := restoreRequest(operation, w.schemas.ProtocolVersion())
	server, err := w.servers.GetLogicalServer(operation.Target.EnvironmentID, operation.Target.ServerID)
	if err != nil {
		return nil, err
	}
	data := map[string]any{"backup_id": parameters.BackupID, "target_instance_ref": server.Record.InstanceRef,
		"data_generation_id": restoreDataGeneration(operation.OperationID), "restore_verified": true, "final_lifecycle_state": string(protocolstate.ServerStopped)}
	if parameters.StartAfterRestore {
		assertion, err := BuildReadinessAssertion(w.schemas, operation, server.Record, restoreReadinessStep, w.assertionTTL)
		if err != nil {
			return nil, err
		}
		data["final_lifecycle_state"] = string(protocolstate.ServerReady)
		data["readiness_assertion"] = json.RawMessage(assertion)
	}
	result := map[string]any{"outcome_summary": "The selected verified backup was restored and validated on the exact managed instance.",
		"operation_type": "server.restore", "affected_resources": []any{server.Record.InstanceRef}, "completed_steps": completedStepSummaries(operation),
		"failed_steps": []any{}, "warnings": []string{}, "unresolved_conditions": []any{}, "audit_event_ids": []string{}, "partial": false, "operation_data": data}
	encoded, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	if err := w.schemas.ValidateJSON("urn:gameserver-controller:"+w.schemas.ProtocolVersion()+":operations:server-restore-result", encoded); err != nil {
		return nil, fmt.Errorf("server.restore typed result is invalid: %w", err)
	}
	return encoded, nil
}

func (w *ServerRestoreWorkflow) BuildFailureResult(_ context.Context, operation store.OperationRecord, step store.OperationStep, failure json.RawMessage) (json.RawMessage, error) {
	failed := []any{}
	if step.StepID != "" && len(failure) > 0 && step.Status == protocolstate.StepFailed {
		failed = append(failed, map[string]any{"step_id": step.StepID, "step_type": step.StepType, "error": failure})
	}
	affected := []any{}
	if len(operation.Target.InstanceRef) > 0 {
		affected = append(affected, operation.Target.InstanceRef)
	}
	unresolved := []any{}
	if step.StepID == "" {
		unresolved = append(unresolved, map[string]any{"condition_id": "server.restore.postcondition_unmet", "description": "The restore outcome or exact data-generation postconditions remain unresolved."})
	}
	result := map[string]any{"outcome_summary": "The selected backup was not proven restored to the exact target.", "operation_type": "server.restore",
		"affected_resources": affected, "completed_steps": completedStepSummaries(operation), "failed_steps": failed, "warnings": []string{},
		"unresolved_conditions": unresolved, "audit_event_ids": []string{}, "partial": operationStep(operation, restoreApplyStep).Attempt > 0}
	return json.Marshal(result)
}

func (w *ServerRestoreWorkflow) ProjectLifecycle(operation store.OperationRecord, current store.StoredLogicalServer) (store.LogicalServer, bool, error) {
	if operation.OperationType != "server.restore" || !restoreProjectionTargetMatches(operation, current.Record) {
		return store.LogicalServer{}, false, errors.New("server.restore lifecycle projection target mismatch")
	}
	next := current.Record
	apply := operationStep(operation, restoreApplyStep)
	if current.Record.LifecycleState == protocolstate.ServerStopped || current.Record.LifecycleState == protocolstate.ServerFailed {
		if apply.Status != protocolstate.StepPending || apply.Attempt > 0 {
			// The dispatched restore starts overwriting the target, so its
			// earlier generation stops being current here.
			next.LifecycleState = protocolstate.ServerRestoring
			next.DesiredState = "stopped"
			next.DataGenerationID = ""
			next.DataGenerationStatus = "unknown"
			return next, true, nil
		}
		return current.Record, false, nil
	}
	if current.Record.LifecycleState != protocolstate.ServerRestoring && current.Record.LifecycleState != protocolstate.ServerStarting && current.Record.LifecycleState != protocolstate.ServerValidating {
		return store.LogicalServer{}, false, fmt.Errorf("server.restore cannot project lifecycle from %q", current.Record.LifecycleState)
	}
	return w.projectRestoreProgress(operation, current.Record, w.projectRestoreDataGeneration(operation, next))
}

// restoreProjectionTargetMatches reports whether the operation targets the
// server and, when it names one, the server's current instance.
func restoreProjectionTargetMatches(operation store.OperationRecord, server store.LogicalServer) bool {
	if server.ServerID != operation.Target.ServerID || server.EnvironmentID != operation.Target.EnvironmentID {
		return false
	}
	return !instanceRefDiffers(operation.Target.InstanceRef, server.InstanceRef)
}

// projectRestoreProgress projects a dispatched restore. The store commits a
// server record only with a lifecycle transition, so next, which carries the
// projected data generation, is returned only when its state changes.
func (w *ServerRestoreWorkflow) projectRestoreProgress(operation store.OperationRecord, current, next store.LogicalServer) (store.LogicalServer, bool, error) {
	if operation.Status == protocolstate.OperationFailed {
		next.LifecycleState = protocolstate.ServerFailed
		return next, true, nil
	}
	parameters, err := restoreRequest(operation, w.schemas.ProtocolVersion())
	if err != nil {
		return store.LogicalServer{}, false, err
	}
	if parameters.StartAfterRestore && operation.Status != protocolstate.OperationSucceeded {
		if state, starting := restoreStartLifecycle(operation); starting {
			next.LifecycleState = state
			next.DesiredState = "running"
			return restoreLifecycleTransition(current, next)
		}
	}
	if operation.Status != protocolstate.OperationSucceeded {
		return current, false, nil
	}
	if !hasValidRestoreResult(operation, current, w.schemas) {
		return store.LogicalServer{}, false, errors.New("terminal server.restore result does not match exact target and data generation")
	}
	next.LifecycleState, next.DesiredState = protocolstate.ServerStopped, "stopped"
	if parameters.StartAfterRestore {
		next.LifecycleState, next.DesiredState = protocolstate.ServerReady, "running"
	}
	return next, true, nil
}

// restoreStartLifecycle is the state a requested runtime start has reached,
// and false before the start step leaves pending.
func restoreStartLifecycle(operation store.OperationRecord) (protocolstate.ServerState, bool) {
	if operationStep(operation, restoreReadinessStep).Status != protocolstate.StepPending {
		return protocolstate.ServerValidating, true
	}
	if operationStep(operation, restoreStartStep).Status != protocolstate.StepPending {
		return protocolstate.ServerStarting, true
	}
	return "", false
}

// restoreLifecycleTransition reports next only when it moves the lifecycle
// state, and otherwise leaves the stored record unchanged.
func restoreLifecycleTransition(current, next store.LogicalServer) (store.LogicalServer, bool, error) {
	if next.LifecycleState == current.LifecycleState {
		return current, false, nil
	}
	return next, true, nil
}

// projectRestoreDataGeneration records which data the target holds. Once the
// restore is proven on the target, the overwritten generation is gone: the
// target holds this operation's new generation, as protocol/lifecycle.md
// requires before the runtime starts. That generation stays known unless a
// runtime start may have written to it and the operation did not succeed. A
// dispatched restore that is not proven leaves the data unknown.
func (w *ServerRestoreWorkflow) projectRestoreDataGeneration(operation store.OperationRecord, next store.LogicalServer) store.LogicalServer {
	backupID := restoreBackupID(operation)
	if restoreApplySucceeded(operation, w.schemas, backupID, next) && restoreInspectionSucceeded(operation, w.schemas, backupID, next) {
		next.DataGenerationID = restoreDataGeneration(operation.OperationID)
		next.DataGenerationStatus = restoreProvenDataStatus(operation)
		return next
	}
	if operationStep(operation, restoreApplyStep).Attempt > 0 {
		next.DataGenerationID = ""
		next.DataGenerationStatus = "unknown"
	}
	return next
}

// restoreProvenDataStatus is "known" for a proven restore unless the runtime
// start was attempted and the operation did not succeed, so the runtime may
// have changed the restored data.
func restoreProvenDataStatus(operation store.OperationRecord) string {
	if operation.Status == protocolstate.OperationSucceeded || !restoreRuntimeStartAttempted(operation) {
		return "known"
	}
	return "unknown"
}

func restoreRuntimeStartAttempted(operation store.OperationRecord) bool {
	start := operationStep(operation, restoreStartStep)
	return start.Attempt > 0 || (start.StepID != "" && start.Status != protocolstate.StepPending && start.Status != protocolstate.StepSkipped)
}

func restoreBackupID(operation store.OperationRecord) string {
	parameters, _ := restoreRequest(operation, operation.ProtocolVersion)
	return parameters.BackupID
}

func hasValidRestoreResult(operation store.OperationRecord, server store.LogicalServer, schemas schemaRuntime) bool {
	parameters, err := restoreRequest(operation, schemas.ProtocolVersion())
	if err != nil {
		return false
	}
	var result struct {
		OperationType string            `json:"operation_type"`
		OperationData restoreResultData `json:"operation_data"`
	}
	if json.Unmarshal(operation.Result, &result) != nil {
		return false
	}
	if result.OperationType != "server.restore" {
		return false
	}
	data := result.OperationData
	if !restoreResultBindsOperation(data, operation, parameters.BackupID) {
		return false
	}
	if !restoreResultManifestBound(data, server) {
		return false
	}
	if parameters.StartAfterRestore {
		if !restoreResultReadinessBound(data, schemas) {
			return false
		}
	} else if data.Final != string(protocolstate.ServerStopped) {
		return false
	}
	return schemas.ValidateJSON("urn:gameserver-controller:"+schemas.ProtocolVersion()+":operations:server-restore-result", operation.Result) == nil
}

type restoreResultData struct {
	BackupID   string          `json:"backup_id"`
	Instance   json.RawMessage `json:"target_instance_ref"`
	Generation string          `json:"data_generation_id"`
	Verified   bool            `json:"restore_verified"`
	Final      string          `json:"final_lifecycle_state"`
	Assertion  json.RawMessage `json:"readiness_assertion"`
}

func restoreResultBindsOperation(data restoreResultData, operation store.OperationRecord, backupID string) bool {
	return data.BackupID == backupID && data.Generation == restoreDataGeneration(operation.OperationID) && data.Verified
}

func restoreResultManifestBound(data restoreResultData, server store.LogicalServer) bool {
	return equalJSON(data.Instance, server.InstanceRef)
}

func restoreResultReadinessBound(data restoreResultData, schemas schemaRuntime) bool {
	if data.Final != string(protocolstate.ServerReady) || !isObject(data.Assertion) {
		return false
	}
	return schemas.ValidateJSON("urn:gameserver-controller:"+schemas.ProtocolVersion()+":lifecycle:readiness-assertion", data.Assertion) == nil
}

var _ Definition = (*ServerRestoreWorkflow)(nil)
var _ LifecycleProjector = (*ServerRestoreWorkflow)(nil)
var _ StepStreamTransfers = (*ServerRestoreWorkflow)(nil)
