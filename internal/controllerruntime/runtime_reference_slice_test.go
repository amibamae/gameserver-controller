package controllerruntime

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/authkey"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// TestReferenceControllerLifecycle drives the workflow through normal
// configuration, authorization, acceptance, the runner, and the durable store.
func TestReferenceControllerLifecycle(t *testing.T) {
	fixture := prepareReferenceFixture(t)
	controller := fixture.open(t, false)
	cleanupReferenceController(t, controller)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	controller.StartRunner(ctx, nil)

	defined := runReferenceOperation(t, ctx, controller, "server.define", referenceDefinition())
	assertReferenceResult(t, controller, defined, protocolstate.ServerUnprovisioned)
	assertReferenceUnsafeRequestsRejected(t, ctx, controller, fixture.dir)
	provisioned := runReferenceOperation(t, ctx, controller, "server.provision", referenceProvisionRequest())
	initial := assertReferenceReady(t, controller, provisioned)
	assertReferenceStartRejectedWhileReady(t, ctx, controller)

	stopped := runReferenceOperation(t, ctx, controller, "server.stop", referenceDocument{"drain": false})
	assertReferenceResult(t, controller, stopped, protocolstate.ServerStopped)
	started := runReferenceOperation(t, ctx, controller, "server.start", referenceDocument{"expected_instance_ref": referenceInstance()})
	final := assertReferenceReady(t, controller, started)
	if want := startedGeneration(started.OperationID, initial.DataGenerationID); initial.DataGenerationID == "" || final.DataGenerationID != want {
		t.Fatalf("started server generation = %q, want %q after %q", final.DataGenerationID, want, initial.DataGenerationID)
	}

	assertReferenceRuntimeIncarnations(t, provisioned, started)
	assertReferenceLifecycleCalls(t, fixture.dir)
	t.Run("replay completed start after transition", func(t *testing.T) {
		assertReferenceStartReplay(t, ctx, controller, started)
		assertReferenceLifecycleCalls(t, fixture.dir)
	})
}

func TestReferenceControllerRefusesTargetsWithoutOptIn(t *testing.T) {
	f := prepareReferenceFixture(t)
	controller := f.openConfig(t, f.configText(t, false)+referenceOptOutServerYAML())
	cleanupReferenceController(t, controller)

	for _, operation := range []string{"server.provision", "server.start", "server.stop"} {
		assertReferenceMixedTargets(t, controller, operation)
	}
	assertReferenceOptOutAdmission(t, controller)
	assertReferenceCalls(t, f.dir, "hosting", []string{})
	assertReferenceCalls(t, f.dir, "execution", []string{})
	assertReferenceCalls(t, f.dir, "game", []string{})
}

func assertReferenceMixedTargets(t *testing.T, controller *Runtime, operation string) {
	t.Helper()
	if !controller.SupportsOperation(operation) || !controller.SupportsServerOperation(operation, referenceServer, referenceEnvironment) {
		t.Errorf("mixed configuration did not advertise %s for the opted-in server", operation)
	}
	if controller.SupportsServerOperation(operation, referenceOptOutServer, referenceEnvironment) {
		t.Errorf("mixed configuration advertised %s for the opted-out server", operation)
	}
	if controller.SupportsServerOperation(operation, referenceServer, "unused-production") {
		t.Errorf("mixed configuration advertised %s in the wrong environment", operation)
	}
}

const referenceOptOutServer = "without-reference"

func assertReferenceOptOutAdmission(t *testing.T, controller *Runtime) {
	t.Helper()
	const operation = "server.provision"
	request := referenceProvisionRequest()
	request["server_id"] = referenceOptOutServer
	record := store.OperationRecord{
		OperationType: operation, Target: store.OperationTarget{ServerID: referenceOptOutServer, EnvironmentID: referenceEnvironment},
		RequestSnapshot: store.RequestSnapshot{OperationType: operation, Parameters: referenceJSON(t, request)},
	}
	principal := authkey.Principal{KeyID: "test-key", ActorID: "test-operator", Scopes: []authkey.Scope{
		{Permission: operation, Environment: referenceEnvironment, Resource: referenceOptOutServer},
	}}
	accepted, replayed, err := controller.Accept(context.Background(), principal, "opt-out-key", record)
	if !errors.Is(err, ErrUnsupportedOperation) || replayed || accepted.Record.OperationID != "" {
		t.Fatalf("opted-out target provision returned %q, replayed %v, error %v", accepted.Record.OperationID, replayed, err)
	}
	scope := store.LogicalServerLockScope(referenceEnvironment, referenceOptOutServer)
	if lock, err := controller.Store.GetResourceLock(scope); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("opted-out provision left a lock: %+v, %v", lock, err)
	}
}

func referenceOptOutServerYAML() string {
	return fmt.Sprintf(`  - id: %s
    environment_id: %s
    adapters: {hosting: %s, storage: %s, execution: %s, game: %s}
    network: {join_mode: none}
    lifecycle: {require_verified_backup_before_destroy: true, require_approval_for_destroy: true}
`, referenceOptOutServer, referenceEnvironment, referenceHosting, referenceStorage, referenceExecution, referenceGame)
}

func assertReferenceUnsafeRequestsRejected(t *testing.T, ctx context.Context, controller *Runtime, directory string) {
	t.Helper()
	request := referenceProvisionRequest()
	request["plan_id"] = "unconfigured-plan"
	_, _, err := acceptReferenceOperation(t, ctx, controller, "server.provision", request)
	if err == nil || !strings.Contains(err.Error(), "trusted server provision profile does not exactly satisfy the selected request") {
		t.Fatalf("provision without the pinned plan returned %v", err)
	}
	_, _, err = acceptReferenceOperation(t, ctx, controller, "server.backup", referenceDocument{"backup_profile": referenceStorage})
	if !errors.Is(err, ErrUnsupportedOperation) {
		t.Fatalf("unwired backup returned %v, want ErrUnsupportedOperation", err)
	}
	if calls := referenceCalls(t, directory, "hosting"); len(calls) != 0 {
		t.Fatalf("rejected requests reached the hosting adapter: %v", calls)
	}
}

func assertReferenceLifecycleCalls(t *testing.T, directory string) {
	t.Helper()
	assertReferenceCalls(t, directory, "hosting", []string{
		"hosting.instance.create", "hosting.instance.wait", "hosting.bootstrap.deliver", "hosting.bootstrap.inspect",
		"hosting.instance.inspect", "hosting.instance.inspect",
	})
	assertReferenceCalls(t, directory, "execution", []string{
		"execution.unit.create", "execution.unit.start", "execution.unit.inspect",
		"execution.unit.inspect", "execution.unit.graceful_stop", "execution.unit.start", "execution.unit.inspect",
	})
	assertReferenceCalls(t, directory, "game", []string{
		"game.install", "game.readiness.check", "game.save.request", "game.readiness.check",
	})
}

func assertReferenceRuntimeIncarnations(t *testing.T, provisioned, started store.OperationRecord) {
	t.Helper()
	provisionID := referenceRuntimeValue(t, provisioned, "inspect-unit")
	if provisionID != "unit-incarnation-1" {
		t.Fatalf("provision observed runtime %q, want first runtime", provisionID)
	}
	startID := referenceRuntimeValue(t, started, "verify-runtime")
	readinessID := referenceRuntimeValue(t, started, "check-readiness")
	if startID != "unit-incarnation-2" || readinessID != startID {
		t.Fatalf("start/runtime readiness IDs = %q / %q, want the second incarnation", startID, readinessID)
	}
}

func referenceRuntimeValue(t *testing.T, operation store.OperationRecord, stepID string) string {
	t.Helper()
	step := referenceStep(t, operation, stepID)
	var output struct {
		RuntimeID string `json:"runtime_id"`
	}
	if err := json.Unmarshal(step.Output, &output); err != nil {
		t.Fatalf("%s step %s output: %v", operation.OperationType, stepID, err)
	}
	return output.RuntimeID
}

func assertReferenceStartRejectedWhileReady(t *testing.T, ctx context.Context, controller *Runtime) {
	t.Helper()
	_, _, err := acceptReferenceOperation(t, ctx, controller, "server.start", referenceDocument{})
	if err == nil || !strings.Contains(err.Error(), "server.start requires a stopped logical server with a managed instance") {
		t.Fatalf("start while ready returned %v, want stopped precondition refusal", err)
	}
}

func assertReferenceStartReplay(t *testing.T, ctx context.Context, controller *Runtime, original store.OperationRecord) {
	t.Helper()
	replay, replayed, err := acceptReferenceOperation(t, ctx, controller, "server.start", referenceDocument{"expected_instance_ref": referenceInstance()})
	if err != nil || !replayed || replay.Record.OperationID != original.OperationID {
		t.Fatalf("completed start replay = id %q, replayed %v, error %v; want original %q", replay.Record.OperationID, replayed, err, original.OperationID)
	}
	if replay.Record.Status != protocolstate.OperationSucceeded || !reflect.DeepEqual(replay.Record.Result, original.Result) {
		t.Fatalf("completed start replay returned different outcome or result: %s %s", replay.Record.Status, replay.Record.Result)
	}
}

func cleanupReferenceController(t *testing.T, controller *Runtime) {
	t.Helper()
	t.Cleanup(func() {
		if err := controller.Close(); err != nil {
			t.Error(err)
		}
	})
}

const referenceArtifactURI = "https://example.invalid/paper.jar"

type referenceFixture struct{ fixture }

func prepareReferenceFixture(t *testing.T) referenceFixture {
	t.Helper()
	fixture := newFixture(t)
	if err := os.WriteFile(filepath.Join(fixture.credentials, "test-v1"), []byte(strings.Repeat("k", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	return referenceFixture{fixture}
}

func (f referenceFixture) open(t *testing.T, pauseCreate bool) *Runtime {
	t.Helper()
	return f.openConfig(t, f.configText(t, pauseCreate))
}

func (f referenceFixture) openConfig(t *testing.T, text string) *Runtime {
	t.Helper()
	value := f.load(t, text)
	controller, err := f.build(t, value, f.credentials)
	if err != nil {
		t.Fatalf("build reference controller: %v", err)
	}
	return controller
}

func (f referenceFixture) configText(t *testing.T, pauseCreate bool) string {
	t.Helper()
	return fmt.Sprintf(`schema_version: 1
controller:
  mode: local
  state_store: {type: bbolt, path: ./state/controller.db}
  audit: {enabled: true, destination: local}
  defaults: {operation_timeout: 1m, retry_limit: 1}
  idempotency_keys:
    active: v1
    versions: {v1: systemd-credential://test-v1}
%sadapters:
%s
%s
%s
  - {id: %s, category: storage}
environments:
  - {id: unused-production, classification: production, production_backup_access: read_write}
  - {id: %s, classification: staging, production_backup_access: read_only}
servers:
  - id: %s
    environment_id: %s
    adapters: {hosting: %s, storage: %s, execution: %s, game: %s}
    network: {join_mode: none}
    lifecycle:
      require_verified_backup_before_destroy: true
      require_approval_for_destroy: true
      reference:
        provider: reference
        capacity_group: shared_nonproduction
        capacity_limit: 2
        capacity_group_limit: 2
        region_id: region-test
        plan_id: small
        os: %s
        bootstrap: %s
        game_release_id: %s
        artifact_uri: %s
        artifact_checksum: %s
        unit_id: %s
        execution_profile: paper-default
        release_channel: stable
        readiness_check_set_id: %s
        required_checks: [%s]
`,
		f.releaseManifestYAML(t),
		f.processAdapterYAML(t, referenceHosting, "hosting", pauseCreate),
		f.processAdapterYAML(t, referenceExecution, "execution", false),
		f.processAdapterYAML(t, referenceGame, "game", false), referenceStorage,
		referenceEnvironment, referenceServer, referenceEnvironment, referenceHosting, referenceStorage, referenceExecution, referenceGame,
		referenceJSON(t, referenceOS()), referenceJSON(t, referenceBootstrap()), referenceRelease, referenceArtifactURI, referenceJSON(t, referenceArtifactChecksum()),
		referenceUnit, referenceReadinessSet, referenceJSON(t, referenceCheckSet()))
}

func (f referenceFixture) processAdapterYAML(t *testing.T, id, category string, pauseCreate bool) string {
	t.Helper()
	settings := []string{referenceAdapterEnv + "=" + id, referenceDirectoryEnv + "=" + f.dir, referenceChildRace}
	if pauseCreate {
		settings = append(settings, referencePauseEnv+"=1")
	}
	return fmt.Sprintf(`  - id: %s
    category: %s
    implementation: process
    process:
      path: %s
      args: ["-test.run=^TestHelperReferenceAdapter$"]
      env: %s`, id, category, strconv.Quote(f.executable), referenceJSON(t, settings))
}

func referenceJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func referenceDefinition() referenceDocument {
	return referenceDocument{"server_id": referenceServer, "environment_id": referenceEnvironment, "display_name": "Reference Paper",
		"hosting_profile": referenceHosting, "storage_profile": referenceStorage,
		"game":      referenceDocument{"adapter_id": referenceGame, "release_channel": "stable"},
		"execution": referenceDocument{"adapter_id": referenceExecution, "profile": "paper-default"}}
}

func referenceProvisionRequest() referenceDocument {
	return referenceDocument{"server_id": referenceServer, "environment_id": referenceEnvironment, "hosting_adapter_id": referenceHosting,
		"region_id": "region-test", "plan_id": "small", "os": referenceOS(), "bootstrap": referenceBootstrap(),
		"game":      referenceDocument{"adapter_id": referenceGame, "release_ref": referenceRelease},
		"execution": referenceDocument{"adapter_id": referenceExecution, "profile": "paper-default"}}
}

func acceptReferenceOperation(t *testing.T, ctx context.Context, controller *Runtime, operation string, parameters referenceDocument) (store.StoredOperation, bool, error) {
	t.Helper()
	return acceptKeyedReferenceOperation(t, ctx, controller, referenceRequest{operation, operation, parameters})
}

// referenceRequest is one accepted request: its operation, Idempotency-Key
// and parameters.
type referenceRequest struct {
	operation, key string
	parameters     referenceDocument
}

func acceptKeyedReferenceOperation(t *testing.T, ctx context.Context, controller *Runtime, request referenceRequest) (store.StoredOperation, bool, error) {
	t.Helper()
	operation, parameters := request.operation, request.parameters
	record := store.OperationRecord{
		OperationType: operation, Target: store.OperationTarget{ServerID: referenceServer, EnvironmentID: referenceEnvironment},
		RequestSnapshot: store.RequestSnapshot{OperationType: operation, Parameters: referenceJSON(t, parameters)},
	}
	principal := authkey.Principal{KeyID: "test-key", ActorID: "test-operator", Scopes: []authkey.Scope{
		{Permission: operation, Environment: referenceEnvironment, Resource: referenceServer},
	}}
	if operation == "server.backup" {
		principal.Scopes = append(principal.Scopes, authkey.Scope{
			Permission: "storage.backup.write", Environment: referenceEnvironment, Resource: referenceServer,
		})
	}
	return controller.Accept(ctx, principal, request.key, record)
}

func runReferenceOperation(t *testing.T, ctx context.Context, controller *Runtime, operation string, parameters referenceDocument) store.OperationRecord {
	t.Helper()
	return runKeyedReferenceOperation(t, ctx, controller, referenceRequest{operation, operation, parameters})
}

func runKeyedReferenceOperation(t *testing.T, ctx context.Context, controller *Runtime, request referenceRequest) store.OperationRecord {
	t.Helper()
	result, replayed, err := acceptKeyedReferenceOperation(t, ctx, controller, request)
	if err != nil || replayed {
		t.Fatalf("accept %s = replayed %v, %v", request.operation, replayed, err)
	}
	return waitReferenceOperation(t, ctx, controller, result.Record.OperationID)
}

func waitReferenceOperation(t *testing.T, ctx context.Context, controller *Runtime, operationID string) store.OperationRecord {
	t.Helper()
	return waitReferenceOperationState(t, ctx, controller, operationID, protocolstate.OperationSucceeded)
}

func waitReferenceOperationState(t *testing.T, ctx context.Context, controller *Runtime, operationID string, expected protocolstate.OperationStatus) store.OperationRecord {
	t.Helper()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		current, err := controller.Store.GetOperation(operationID)
		if err != nil {
			t.Fatal(err)
		}
		if current.Record.Status == expected {
			return current.Record
		}
		if protocolstate.IsTerminalOperation(current.Record.Status) || current.Record.Status == protocolstate.OperationNeedsOperator {
			failReferenceOperation(t, current.Record, expected)
		}
		select {
		case <-ctx.Done():
			failReferenceOperation(t, current.Record, expected)
		case <-ticker.C:
		}
	}
}

func failReferenceOperation(t *testing.T, operation store.OperationRecord, expected protocolstate.OperationStatus) {
	t.Helper()
	for _, step := range operation.Steps {
		t.Logf("step %s = %s (attempt %d): %s", step.StepID, step.Status, step.Attempt, step.Error)
	}
	t.Fatalf("%s did not reach %s (%s): %s", operation.OperationType, expected, operation.Status, operation.Error)
}

func assertReferenceResult(t *testing.T, controller *Runtime, operation store.OperationRecord, expected protocolstate.ServerState) store.LogicalServer {
	t.Helper()
	schema := "urn:gameserver-controller:" + controller.Schemas.ProtocolVersion() + ":operations:" + strings.ReplaceAll(operation.OperationType, ".", "-") + "-result"
	if err := controller.Schemas.ValidateJSON(schema, operation.Result); err != nil {
		t.Fatalf("%s result does not match its typed schema: %v", operation.OperationType, err)
	}
	result := referenceResultData(t, operation)
	if result["lifecycle_state"] != string(expected) || result["server_id"] != referenceServer || result["environment_id"] != referenceEnvironment {
		t.Fatalf("%s result state or target differs from %s/%s %q: %s", operation.OperationType, referenceEnvironment, referenceServer, expected, operation.Result)
	}
	server, err := controller.Store.GetLogicalServer(referenceEnvironment, referenceServer)
	if err != nil || server.Record.LifecycleState != expected {
		t.Fatalf("durable lifecycle state = %q, %v; want %q", server.Record.LifecycleState, err, expected)
	}
	return server.Record
}

func referenceResultData(t *testing.T, operation store.OperationRecord) referenceDocument {
	t.Helper()
	var typed struct {
		Data referenceDocument `json:"operation_data"`
	}
	if err := json.Unmarshal(operation.Result, &typed); err != nil {
		t.Fatalf("decode durable %s result: %v", operation.OperationType, err)
	}
	return typed.Data
}

func assertReferenceReady(t *testing.T, controller *Runtime, operation store.OperationRecord) store.LogicalServer {
	t.Helper()
	server := assertReferenceResult(t, controller, operation, protocolstate.ServerReady)
	var storedInstance referenceDocument
	if err := json.Unmarshal(server.InstanceRef, &storedInstance); err != nil {
		t.Fatalf("decode durable instance reference: %v", err)
	}
	typed := referenceResultData(t, operation)
	assertion, _ := typed["readiness_assertion"].(referenceDocument)
	if !reflect.DeepEqual(storedInstance, referenceInstance()) || !reflect.DeepEqual(typed["instance_ref"], storedInstance) {
		t.Fatalf("result or server points to a different instance: %s, %s", operation.Result, server.InstanceRef)
	}
	if assertion["readiness_check_set_id"] != referenceReadinessSet || !reflect.DeepEqual(assertion["instance_ref"], storedInstance) {
		t.Fatalf("readiness result targets a different check set or instance: %v", assertion)
	}
	return server
}

func referenceStep(t *testing.T, operation store.OperationRecord, id string) store.OperationStep {
	t.Helper()
	for _, step := range operation.Steps {
		if step.StepID == id {
			return step
		}
	}
	t.Fatalf("operation %s lacks durable step %q", operation.OperationType, id)
	return store.OperationStep{}
}

func referenceCalls(t *testing.T, directory, category string) []referenceCall {
	t.Helper()
	file, err := os.Open(filepath.Join(directory, category+".jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	}()
	var calls []referenceCall
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var call referenceCall
		if err := json.Unmarshal(scanner.Bytes(), &call); err != nil {
			t.Fatal(err)
		}
		calls = append(calls, call)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return calls
}

func assertReferenceCalls(t *testing.T, directory, category string, expected []string) []referenceCall {
	t.Helper()
	calls := referenceCalls(t, directory, category)
	capabilities := make([]string, 0, len(calls))
	for _, call := range calls {
		capabilities = append(capabilities, call.Capability)
	}
	if !reflect.DeepEqual(capabilities, expected) {
		t.Fatalf("%s sent %v, want %v", category, capabilities, expected)
	}
	return calls
}
