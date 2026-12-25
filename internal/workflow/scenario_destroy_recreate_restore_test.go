package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// This is a component-level scenario: real ServerDestroyWorkflow and
// ServerProvisionWorkflow definitions run by the real engine against ONE bolt
// store, with scripted fake adapters. No controller process runs.
//
// Composition choice: the existing destroy and provision fixtures each open
// their own store, so neither can be reused whole. Stage one reuses the shared
// stop fixture and seedKnownDestroyGeneration to reach a stopped server with a
// known data generation, then builds its own destroy operation on that store.
// Stage two takes only the scripted provision adapters and restore profile
// from newProvisionPlanFixture (its own store is never used) and runs
// server.provision on the SAME store the destroy just changed. Hosting
// capabilities are split across two scripted fakes with the same adapter ID,
// so provider call counts are summed over both.
//
// The scenario uses a seeded backup served by test resolvers so destroy and
// provision-restore see the same record. The backup-to-destroy pipeline
// tests separately exercise a backup produced by ServerBackupWorkflow.

const (
	scenarioBackupID        = destroyTestBackupID
	scenarioStorageProfile  = "test-storage" // the storage_profile seedStoppedStartTestServer defines
	scenarioObjectData      = "scenario-world-bytes"
	scenarioDestroyOp       = "scenario-destroy"
	scenarioProvisionOp     = "scenario-provision"
	scenarioNewInstance     = `{"adapter_id":"hosting.fake","environment_id":"staging","resource_kind":"instance","external_id":"vm-scenario-recreated"}`
	scenarioRestoreExecRef  = `{"adapter_id":"game.paper","environment_id":"staging","resource_kind":"restore-execution","external_id":"restore-scenario-1"}`
	scenarioBootstrapExecID = `{"adapter_id":"hosting.fake","environment_id":"staging","resource_kind":"bootstrap-execution","external_id":"bootstrap-scenario-1"}`
)

// scenarioBackup is the one verified offline backup both workflows resolve.
type scenarioBackup struct {
	result    json.RawMessage
	objectRef json.RawMessage
	requested []string
}

func newScenarioBackup(t *testing.T) *scenarioBackup {
	t.Helper()
	digest := sha256.Sum256([]byte(scenarioObjectData))
	objectRef := mustMarshal(t, map[string]any{"adapter_id": "storage.fake", "storage_profile_id": scenarioStorageProfile,
		"environment_id": startTestEnvID, "container": "game-backups", "key": "backups/" + scenarioBackupID + "/world.tar", "version_id": "object-version-1"})
	created := time.Now().UTC().Format(time.RFC3339Nano)
	manifest := mustMarshal(t, map[string]any{"manifest_version": "1", "backup_id": scenarioBackupID, "server_id": startTestServerID,
		"environment_id": startTestEnvID, "data_generation_id": destroyTestGeneration, "created_at": created,
		"source_operation_id": scenarioBackupID, "game": map[string]any{"adapter_id": "game.paper", "name": "Paper", "version": "1.21.4"},
		"consistency": map[string]any{"mode": "offline", "evidence": "runtime stopped"},
		"objects": []any{map[string]any{"object_ref": objectRef, "size_bytes": len(scenarioObjectData),
			"checksum_algorithm": "sha256", "checksum": hex.EncodeToString(digest[:])}}})
	result := mustMarshal(t, map[string]any{"outcome_summary": "Backup verified", "operation_type": "server.backup", "affected_resources": []any{},
		"completed_steps": []any{}, "failed_steps": []any{}, "warnings": []any{}, "unresolved_conditions": []any{}, "audit_event_ids": []any{}, "partial": false,
		"operation_data": map[string]any{"backup_id": scenarioBackupID, "environment_id": startTestEnvID, "data_generation_id": destroyTestGeneration,
			"manifest": manifest, "verified_at": created, "final_lifecycle_state": "stopped"}})
	return &scenarioBackup{result: result, objectRef: objectRef}
}

func (b *scenarioBackup) manifest() json.RawMessage {
	return stepField(stepField(b.result, "operation_data"), "manifest")
}

func (b *scenarioBackup) lookup(id string) error {
	b.requested = append(b.requested, id)
	if id != scenarioBackupID {
		return fmt.Errorf("unknown backup %q", id)
	}
	return nil
}

// ResolveVerifiedServerBackup derives the destroy view from the same stored
// result the provision restore reads.
func (b *scenarioBackup) ResolveVerifiedServerBackup(_ context.Context, _ store.LogicalServer, profile, id string) (VerifiedServerBackup, error) {
	if err := b.lookup(id); err != nil {
		return VerifiedServerBackup{}, err
	}
	var manifest struct {
		BackupID         string                `json:"backup_id"`
		ServerID         string                `json:"server_id"`
		EnvironmentID    string                `json:"environment_id"`
		DataGenerationID string                `json:"data_generation_id"`
		Consistency      struct{ Mode string } `json:"consistency"`
	}
	if err := json.Unmarshal(b.manifest(), &manifest); err != nil {
		return VerifiedServerBackup{}, err
	}
	return VerifiedServerBackup{BackupID: manifest.BackupID, ServerID: manifest.ServerID, EnvironmentID: manifest.EnvironmentID,
		StorageProfile: profile, DataGenerationID: manifest.DataGenerationID, SourceInstanceRef: json.RawMessage(startTestInstance),
		IntegrityVerified: true, ConsistencyMode: manifest.Consistency.Mode}, nil
}

func (b *scenarioBackup) ResolveServerProvisionBackup(_ context.Context, _ store.LogicalServer, _, id string) (VerifiedProvisionBackup, error) {
	if err := b.lookup(id); err != nil {
		return VerifiedProvisionBackup{}, err
	}
	return VerifiedProvisionBackup{Result: append(json.RawMessage(nil), b.result...), IntegrityVerified: true}, nil
}

// OpenServerProvisionBackupObject is called with the storage profile, not
// the backup ID; the exact object reference binds the backup.
func (b *scenarioBackup) OpenServerProvisionBackupObject(_ context.Context, _ store.LogicalServer, profile string, object json.RawMessage) (io.ReadCloser, error) {
	if profile != scenarioStorageProfile {
		return nil, fmt.Errorf("unexpected storage profile %q", profile)
	}
	if !equalJSON(object, b.objectRef) {
		return nil, fmt.Errorf("unexpected object reference %s", object)
	}
	return io.NopCloser(strings.NewReader(scenarioObjectData)), nil
}

// restoreStreamGame is the scripted game adapter that, like a real one,
// reads every controller-provided stream, and records what it received.
type restoreStreamGame struct {
	*fakeadapter.Scripted
	received []string
}

func (g *restoreStreamGame) Invoke(ctx context.Context, request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	for _, transfer := range request.Params.RequestContext.StreamTransfers {
		stream, err := request.Params.RequestContext.OpenStream(transfer.TransferID)
		if err != nil {
			return adapter.InvokeResponse{}, err
		}
		data, readErr := io.ReadAll(stream)
		if closeErr := stream.Close(); readErr != nil || closeErr != nil {
			return adapter.InvokeResponse{}, fmt.Errorf("read restore stream: %v, %v", readErr, closeErr)
		}
		g.received = append(g.received, string(data))
	}
	return g.Scripted.Invoke(ctx, request)
}

type scenarioScript struct {
	fake       *fakeadapter.Scripted
	capability string
	outputs    []json.RawMessage
}

func applyScenarioScripts(t *testing.T, scripts []scenarioScript, observedAt time.Time) {
	t.Helper()
	for _, script := range scripts {
		replies := make([]fakeadapter.Reply, len(script.outputs))
		for i, output := range script.outputs {
			replies[i] = fakeadapter.Reply{Outcome: adapter.OutcomeCompleted, Output: output, ObservedAt: observedAt}
		}
		if err := script.fake.SetScript(script.capability, replies...); err != nil {
			t.Fatal(err)
		}
	}
}

func scenarioEngine(t *testing.T, base serverStartFixture, registry *adapter.Registry, operationType string, definition Definition) *Engine {
	t.Helper()
	definitions := NewDefinitions()
	if err := definitions.Register(operationType, definition); err != nil {
		t.Fatal(err)
	}
	engine, err := NewEngine(base.store, registry, base.schemas, definitions, &testResumeAuthorizer{}, time.Minute, 3)
	if err != nil {
		t.Fatal(err)
	}
	return engine
}

// scenarioPlanner is a workflow definition that also plans its steps.
type scenarioPlanner interface {
	Definition
	BuildPlan(context.Context, store.OperationRecord) ([]store.OperationStep, error)
}

// acceptScenarioOperation plans operation with definition and accepts it
// on the scenario store under the logical-server lock.
func acceptScenarioOperation(t *testing.T, base serverStartFixture, operation store.OperationRecord, definition scenarioPlanner, proof byte) {
	t.Helper()
	steps, err := definition.BuildPlan(context.Background(), operation)
	if err != nil {
		t.Fatalf("%s BuildPlan: %v", operation.OperationType, err)
	}
	operation.Steps = steps
	if _, _, err := base.store.AcceptOperation(operation, testProof(proof), []string{store.LogicalServerLockScope(startTestEnvID, startTestServerID)}); err != nil {
		t.Fatalf("accept %s: %v", operation.OperationType, err)
	}
}

func scenarioOperation(base serverStartFixture, id, operationType string, instance, parameters json.RawMessage) store.OperationRecord {
	return store.OperationRecord{
		OperationID: id, OperationType: operationType, ProtocolVersion: base.schemas.ProtocolVersion(),
		Target:  store.OperationTarget{ServerID: startTestServerID, EnvironmentID: startTestEnvID, InstanceRef: instance},
		ActorID: "operator-1", IdempotencyKey: id + "-key", RequestFingerprint: "sha256:" + strings.Repeat("c", 64),
		RequestSnapshot: store.RequestSnapshot{OperationType: operationType, Parameters: parameters},
	}
}

// runScenarioDestroy destroys the stopped server, authorized only by the
// scenario backup, and returns the finished operation.
func runScenarioDestroy(t *testing.T, base serverStartFixture, backup *scenarioBackup) (store.StoredOperation, *testServerDestroyAuthorizer) {
	t.Helper()
	return runScenarioDestroyWithBackup(t, base, backup, scenarioBackupID, destroyStoredBackupProfile())
}

func runScenarioDestroyWithBackup(t *testing.T, base serverStartFixture, backup ServerDestroyBackupResolver, backupID string, profiles ServerDestroyProfileResolver) (store.StoredOperation, *testServerDestroyAuthorizer) {
	t.Helper()
	authorizer := &testServerDestroyAuthorizer{}
	destroy, err := NewServerDestroyWorkflow(base.store, base.registry, base.schemas, profiles, backup, authorizer)
	if err != nil {
		t.Fatal(err)
	}
	acceptScenarioOperation(t, base, scenarioDestroyOperation(t, base, backupID), destroy, 91)
	at := time.Now().UTC().Add(time.Minute)
	stamp := func(offset int) string { return at.Add(time.Duration(offset) * time.Second).Format(time.RFC3339Nano) }
	applyScenarioScripts(t, []scenarioScript{
		{base.hosting, "hosting.instance.inspect", []json.RawMessage{
			instanceInspectionOutput(json.RawMessage(startTestInstance), "active", at),
			instanceInspectionOutput(json.RawMessage(startTestInstance), "destroyed", at.Add(3*time.Second))}},
		{base.execution, "execution.unit.inspect", []json.RawMessage{mustMarshal(t, map[string]any{
			"unit_ref": json.RawMessage(startTestUnit), "state": "stopped", "observed_at": stamp(1)})}},
		{base.hosting, "hosting.instance.destroy", []json.RawMessage{mustMarshal(t, map[string]any{
			"instance_ref": json.RawMessage(startTestInstance), "outcome": "completed", "state": "destroyed", "observed_at": stamp(2)})}},
	}, at.Add(3*time.Second))
	finished, err := scenarioEngine(t, base, base.registry, "server.destroy", destroy).Run(context.Background(), scenarioDestroyOp)
	if err != nil {
		t.Fatal(err)
	}
	return finished, authorizer
}

func scenarioDestroyOperation(t *testing.T, base serverStartFixture, backupID string) store.OperationRecord {
	t.Helper()
	parameters := mustMarshal(t, map[string]any{"expected_instance_ref": json.RawMessage(startTestInstance),
		"backup_profile": scenarioStorageProfile, "verified_backup_id": backupID, "approval_id": destroyTestApproval})
	return scenarioOperation(base, scenarioDestroyOp, "server.destroy", json.RawMessage(startTestInstance), parameters)
}

// scenarioProvisionScripts scripts one successful recreate-and-restore on
// the new instance for the provision operation.
func scenarioProvisionScripts(t *testing.T, adapters provisionPlanFixture, game *restoreStreamGame, profile ServerProvisionProfile) []scenarioScript {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	instance := json.RawMessage(scenarioNewInstance)
	target := mustMarshal(t, map[string]any{"server_id": startTestServerID, "environment_id": startTestEnvID, "instance_ref": instance})
	unit := json.RawMessage(provisionTestUnit)
	bootstrap := mustMarshal(t, map[string]any{"instance_ref": instance, "bootstrap_execution_ref": json.RawMessage(scenarioBootstrapExecID),
		"revision": "bootstrap-1", "digest": "sha256:" + strings.Repeat("a", 64), "state": "succeeded", "observed_at": now, "started_at": now,
		"completed_at": now, "exit_code": 0, "validation_evidence": []any{map[string]any{"check_id": "bootstrap-complete", "result": "pass", "observed_at": now}}})
	checksum := map[string]any{"algorithm": "sha256", "digest": strings.Repeat("a", 64)}
	restore := map[string]any{"backup_id": scenarioBackupID, "environment_id": startTestEnvID, "source_data_generation_id": destroyTestGeneration,
		"target": target, "target_data_generation_id": provisionDataGeneration(scenarioProvisionOp),
		"restore_execution_ref": json.RawMessage(scenarioRestoreExecRef), "outcome": "restored", "observed_at": now,
		"validation_checks": []any{map[string]any{"check_id": "world-load.check", "result": "pass", "observed_at": now}}}
	readiness := []any{}
	for _, check := range profile.RequiredChecks {
		readiness = append(readiness, map[string]any{"check_id": check.CheckID, "check_version": check.CheckVersion, "result": "pass", "observed_at": now})
	}
	one := func(value any) []json.RawMessage { return []json.RawMessage{mustMarshal(t, value)} }
	return []scenarioScript{
		{adapters.hosting, "hosting.instance.create", one(map[string]any{"instance_ref": instance, "state": "creating", "observed_at": now})},
		{adapters.hosting, "hosting.instance.wait", one(map[string]any{"instance_ref": instance, "operation_status": "succeeded", "instance_state": "active", "observed_at": now})},
		{adapters.hosting, "hosting.bootstrap.deliver", []json.RawMessage{bootstrap}},
		{adapters.hosting, "hosting.bootstrap.inspect", []json.RawMessage{bootstrap}},
		{adapters.game, "game.install", one(map[string]any{"target": target, "release_id": "paper-test-1", "outcome": "installed", "artifact_verification": "verified",
			"installation_started": true, "observed_at": now, "artifact_results": []any{map[string]any{"artifact_id": "server-jar", "result": "verified",
				"expected_checksum": checksum, "observed_checksum": checksum}}})},
		{game.Scripted, "game.restore", one(restore)},
		{game.Scripted, "game.restore.inspect", one(restore)},
		{adapters.execution, "execution.unit.create", one(map[string]any{"unit_ref": unit, "target": target, "release_id": "paper-test-1",
			"definition_checksum": profile.ArtifactChecksum, "outcome": "created", "state": "stopped", "started_by_request": false,
			"persistent_data_preserved": true, "observed_at": now})},
		{adapters.execution, "execution.unit.start", one(map[string]any{"unit_ref": unit, "outcome": "completed", "state": "running", "observed_at": now})},
		{adapters.execution, "execution.unit.inspect", one(map[string]any{"unit_ref": unit, "state": "running", "observed_at": now, "runtime_id": startTestRuntimeID})},
		{adapters.game, "game.readiness.check", one(map[string]any{"server_id": startTestServerID, "environment_id": startTestEnvID, "instance_ref": instance,
			"game_release_id": "paper-test-1", "observed_at": now, "runtime_id": startTestRuntimeID, "check_results": readiness})},
	}
}

// scenarioProvisionRegistry registers the provision fixture's scripted
// adapters, with the game adapter wrapped to consume restore streams.
func scenarioProvisionRegistry(t *testing.T, adapters provisionPlanFixture) (*adapter.Registry, *restoreStreamGame) {
	t.Helper()
	registry, err := adapter.NewRegistry(adapters.schemas)
	if err != nil {
		t.Fatal(err)
	}
	game := &restoreStreamGame{Scripted: adapters.game}
	for _, implementation := range []adapter.Implementation{adapters.hosting, adapters.execution, game} {
		if err := registry.Register(implementation); err != nil {
			t.Fatal(err)
		}
	}
	return registry, game
}

// runScenarioProvision recreates the destroyed server on a new instance and
// restores the scenario backup onto it.
func runScenarioProvision(t *testing.T, base serverStartFixture, backup *scenarioBackup) (store.StoredOperation, provisionPlanFixture, *restoreStreamGame) {
	t.Helper()
	adapters := newProvisionPlanFixture(t)
	provisionRestoreSetup(t, &adapters) // pins the target release and compatibility/restore check IDs
	profile := adapters.profile
	profile.BackupStorageProfileID = scenarioStorageProfile
	registry, game := scenarioProvisionRegistry(t, adapters)
	provision, err := NewServerProvisionWorkflow(base.store, base.store, registry, base.schemas, &staticProvisionProfileResolver{profile: profile}, time.Minute, backup)
	if err != nil {
		t.Fatal(err)
	}
	var request map[string]any
	if err := json.Unmarshal(adapters.request, &request); err != nil {
		t.Fatal(err)
	}
	request["server_id"] = startTestServerID
	request["restore_backup_id"] = scenarioBackupID
	operation := scenarioOperation(base, scenarioProvisionOp, "server.provision", nil, mustMarshal(t, request))
	acceptScenarioOperation(t, base, operation, provision, 92)
	if _, _, err := base.store.ReserveCapacity(store.CapacityReservation{ProviderAdapterID: "hosting.fake", OperationID: scenarioProvisionOp,
		ServerID: startTestServerID, EnvironmentID: startTestEnvID, CapacityGroup: profile.CapacityGroup, Provider: profile.Provider,
		ResourceKey: provisionResourceKey(scenarioProvisionOp, operation.RequestFingerprint)}, profile.CapacityLimit, profile.CapacityGroupLimit); err != nil {
		t.Fatalf("reserve capacity for the replacement instance: %v", err)
	}
	engine := scenarioEngine(t, base, registry, "server.provision", provision)
	stored, err := base.store.GetOperation(scenarioProvisionOp)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range stored.Record.Steps {
		if step.StepID == provisionCompatibilityStep {
			applyScenarioScripts(t, []scenarioScript{{adapters.game, "game.compatibility.check",
				[]json.RawMessage{provisionCompatibleOutput(t, step, time.Now().UTC())}}}, time.Now().UTC())
		}
	}
	applyScenarioScripts(t, scenarioProvisionScripts(t, adapters, game, profile), time.Now().UTC())
	finished, err := engine.Run(context.Background(), scenarioProvisionOp)
	if err != nil {
		t.Fatal(err)
	}
	return finished, adapters, game
}

func countCapability(fakes []*fakeadapter.Scripted, capability string) int {
	count := 0
	for _, fake := range fakes {
		for _, call := range fake.Calls() {
			if call.Params.Capability == capability {
				count++
			}
		}
	}
	return count
}

func requireScenarioSucceeded(t *testing.T, operation store.StoredOperation, wantSteps int) {
	t.Helper()
	record := operation.Record
	var states []string
	for _, step := range record.Steps {
		states = append(states, fmt.Sprintf("%s:%s/%d", step.StepID, step.Status, step.Attempt))
	}
	if record.Status != protocolstate.OperationSucceeded || len(record.Steps) != wantSteps {
		t.Fatalf("%s status/steps = %s/%d, want succeeded/%d; error=%s steps=%v", record.OperationType, record.Status, len(record.Steps), wantSteps, record.Error, states)
	}
	for _, step := range record.Steps {
		if step.Status != protocolstate.StepSucceeded || step.Attempt != 1 {
			t.Fatalf("%s steps = %v, want every step succeeded on attempt 1", record.OperationType, states)
		}
	}
}

func requireScenarioServer(t *testing.T, base serverStartFixture, state protocolstate.ServerState, instance json.RawMessage, generation string) store.LogicalServer {
	t.Helper()
	server, err := base.store.GetLogicalServer(startTestEnvID, startTestServerID)
	if err != nil {
		t.Fatal(err)
	}
	record := server.Record
	if record.LifecycleState != state || !equalJSON(record.InstanceRef, instance) || record.DataGenerationID != generation {
		t.Fatalf("logical server = %s/%s/%s, want %s/%s/%s", record.LifecycleState, record.InstanceRef, record.DataGenerationID, state, instance, generation)
	}
	return record
}

// scenarioTransitions lists the lifecycle events the two scenario operations
// recorded, failing on any transition the protocol does not allow.
func scenarioTransitions(t *testing.T, server store.LogicalServer) []string {
	t.Helper()
	var got []string
	for _, event := range server.LifecycleEvents {
		if !protocolstate.CanTransitionServer(event.FromState, event.ToState) {
			t.Fatalf("illegal lifecycle event %s -> %s by %s", event.FromState, event.ToState, event.OperationID)
		}
		if event.OperationID == scenarioDestroyOp || event.OperationID == scenarioProvisionOp {
			got = append(got, fmt.Sprintf("%s:%s->%s", event.OperationID, event.FromState, event.ToState))
		}
	}
	return got
}

func requireRestoreBinding(t *testing.T, operation store.OperationRecord, backup *scenarioBackup) {
	t.Helper()
	step := operationStep(operation, provisionRestoreStep)
	source := stepField(step.ResolvedInput, "source_backup")
	bound := stepField(stepField(source, "operation_data"), "manifest")
	if !equalJSON(source, backup.result) || !equalJSON(bound, backup.manifest()) {
		t.Fatalf("restore step source backup = %s, want the exact scenario backup result and manifest", source)
	}
	newGeneration := provisionDataGeneration(scenarioProvisionOp)
	want := map[string]string{"backup_id": `"` + scenarioBackupID + `"`, "source_data_generation_id": `"` + destroyTestGeneration + `"`,
		"target_data_generation_id": `"` + newGeneration + `"`}
	for field, value := range want {
		if got := string(stepField(step.Output, field)); got != value {
			t.Fatalf("restore output %s = %s, want %s", field, got, value)
		}
	}
	if !equalJSON(stepField(stepField(step.Output, "target"), "instance_ref"), json.RawMessage(scenarioNewInstance)) {
		t.Fatalf("restore target = %s, want the new instance", stepField(step.Output, "target"))
	}
}

func TestScenarioDestroyRecreateRestoreFromOneOfflineBackup(t *testing.T) {
	stopped := newServerStopFixture(t, adapter.OutcomeCompleted, adapter.OutcomeCompleted)
	if finished, err := stopped.engine.Run(context.Background(), stopped.operation.Record.OperationID); err != nil || finished.Record.Status != protocolstate.OperationSucceeded {
		t.Fatalf("seed stop = %s, err=%v", finished.Record.Status, err)
	}
	base := stopped.base
	if err := seedKnownDestroyGeneration(base.store, base.schemas.ProtocolVersion()); err != nil {
		t.Fatal(err)
	}
	backup := newScenarioBackup(t)
	seeded := append(json.RawMessage(nil), backup.result...)

	// Stage 1: destroy, authorized only by the verified offline backup.
	destroyed, authorizer := runScenarioDestroy(t, base, backup)
	requireScenarioSucceeded(t, destroyed, 4)
	if authorizer.calls != 2 {
		t.Fatalf("destroy approval checks = %d, want 2 (planning and before dispatch)", authorizer.calls)
	}
	if got := countCapability([]*fakeadapter.Scripted{base.hosting}, "hosting.instance.destroy"); got != 1 {
		t.Fatalf("hosting.instance.destroy calls = %d, want 1", got)
	}
	requireScenarioServer(t, base, protocolstate.ServerDestroyed, nil, destroyTestGeneration)

	// Stage 2: recreate on a new instance and restore that same backup.
	provisioned, adapters, game := runScenarioProvision(t, base, backup)
	requireScenarioSucceeded(t, provisioned, 12)
	hostings := []*fakeadapter.Scripted{base.hosting, adapters.hosting}
	if creates, destroys := countCapability(hostings, "hosting.instance.create"), countCapability(hostings, "hosting.instance.destroy"); creates != 1 || destroys != 1 {
		t.Fatalf("hosting create/destroy calls = %d/%d, want 1/1", creates, destroys)
	}
	if len(game.received) != 1 || game.received[0] != scenarioObjectData {
		t.Fatalf("restore streams received = %q, want exactly the backup object bytes %q", game.received, scenarioObjectData)
	}
	requireRestoreBinding(t, provisioned.Record, backup)
	newGeneration := provisionDataGeneration(scenarioProvisionOp)
	if newGeneration == destroyTestGeneration {
		t.Fatal("restore did not record a new data generation")
	}
	server := requireScenarioServer(t, base, protocolstate.ServerReady, json.RawMessage(scenarioNewInstance), newGeneration)
	if server.DesiredState != "running" || server.DataGenerationStatus != "known" {
		t.Fatalf("restored server desired/generation status = %s/%s, want running/known", server.DesiredState, server.DataGenerationStatus)
	}
	if string(stepField(json.RawMessage(scenarioNewInstance), "external_id")) == string(stepField(json.RawMessage(startTestInstance), "external_id")) {
		t.Fatal("replacement instance reuses the destroyed instance's external_id")
	}

	// The lifecycle went stopped -> destroyed -> ready through legal steps only.
	want := []string{
		"scenario-destroy:stopped->destroying", "scenario-destroy:destroying->destroyed",
		"scenario-provision:destroyed->provisioning", "scenario-provision:provisioning->preparing",
		"scenario-provision:preparing->restoring", "scenario-provision:restoring->starting", "scenario-provision:starting->validating", "scenario-provision:validating->ready",
	}
	if got := scenarioTransitions(t, server); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("scenario lifecycle events = %v, want %v", got, want)
	}

	// The backup used is unchanged and was the only one ever requested.
	if !equalJSON(backup.result, seeded) {
		t.Fatal("the backup record changed during destroy, recreate and restore")
	}
	for _, id := range backup.requested {
		if id != scenarioBackupID {
			t.Fatalf("backup lookups = %v, want only %q", backup.requested, scenarioBackupID)
		}
	}
}
