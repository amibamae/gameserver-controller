package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const staleDestroyBackupError = "resolve verified backup for server.destroy: stored backup does not prove the current generation of the exact instance"

// A backup taken while the server was stopped covers only the data from
// before the next start. Once the server has run again, that backup must not
// authorize destruction (protocol/lifecycle.md section 6).
func TestServerStartMakesTheEarlierBackupStaleForDestroy(t *testing.T) {
	fixture := newRestartGenerationFixture(t)
	if err := fixture.planDestroy(t, "backup-1"); err != nil {
		t.Fatalf("destroy plan before the start = %v, want the current backup accepted", err)
	}

	atDispatch := fixture.startAgain(t, fixture.base.workflow)
	if atDispatch.LifecycleState != protocolstate.ServerStarting || atDispatch.DataGenerationStatus != "known" {
		t.Fatalf("server at start dispatch = %s with %s generation, want starting/known", atDispatch.LifecycleState, atDispatch.DataGenerationStatus)
	}
	if atDispatch.DataGenerationID == "" || atDispatch.DataGenerationID == destroyTestGeneration {
		t.Fatalf("generation at start dispatch = %q, want a new one before the runtime can write", atDispatch.DataGenerationID)
	}
	if ready := fixture.server(t); ready.LifecycleState != protocolstate.ServerReady || ready.DataGenerationID != atDispatch.DataGenerationID {
		t.Fatalf("ready server = %s with generation %q, want ready with %q", ready.LifecycleState, ready.DataGenerationID, atDispatch.DataGenerationID)
	}

	fixture.stopAgain(t)
	if stopped := fixture.server(t); stopped.LifecycleState != protocolstate.ServerStopped || stopped.DataGenerationID != atDispatch.DataGenerationID {
		t.Fatalf("stopped server = %s with generation %q, want stopped with %q", stopped.LifecycleState, stopped.DataGenerationID, atDispatch.DataGenerationID)
	}
	if err := fixture.planDestroy(t, "backup-1"); err == nil || err.Error() != staleDestroyBackupError {
		t.Fatalf("destroy plan with the backup from before the start = %v, want %s", err, staleDestroyBackupError)
	}
}

// The controller released with Protocol 1.0.0 kept the generation on start,
// so the earlier backup and a fresh one carry the same ID. The server's
// history must still tell them apart, because an upgrade does not rewrite
// stored servers.
func TestDestroyRefusesBackupFromBeforeAStartThatKeptTheGeneration(t *testing.T) {
	fixture := newRestartGenerationFixture(t)
	fixture.startAgain(t, generationKeepingStart{fixture.base.workflow})
	fixture.stopAgain(t)
	stopped := fixture.server(t)
	if stopped.LifecycleState != protocolstate.ServerStopped || stopped.DataGenerationID != destroyTestGeneration || stopped.DataGenerationStatus != "known" {
		t.Fatalf("restarted server = %s with %q (%s), want the old code's unchanged known generation", stopped.LifecycleState, stopped.DataGenerationID, stopped.DataGenerationStatus)
	}
	const want = restartedSinceBackupError
	if err := fixture.planDestroy(t, "backup-1"); err == nil || err.Error() != want {
		t.Fatalf("destroy plan with the backup from before the start = %v, want %s", err, want)
	}

	fresh := strings.ReplaceAll(string(completedDestroyBackupResult(stopped)), "backup-1", "backup-2")
	seedStoredBackup(t, fixture.base.store, storedBackupSeed{id: "backup-2", version: fixture.base.schemas.ProtocolVersion(), result: json.RawMessage(fresh), proof: 63})
	if err := fixture.planDestroy(t, "backup-2"); err != nil {
		t.Fatalf("destroy plan with a backup from after the start = %v, want it accepted", err)
	}
	if err := fixture.planDestroy(t, "backup-1"); err == nil || err.Error() != want {
		t.Fatalf("destroy plan with the earlier backup after a fresh one = %v, want %s", err, want)
	}
}

// generationKeepingStart is server.start in the controller released with
// Protocol 1.0.0: it commits the same states but leaves the data generation unchanged.
type generationKeepingStart struct{ *ServerStartWorkflow }

func (w generationKeepingStart) ProjectLifecycle(operation store.OperationRecord, current store.StoredLogicalServer) (store.LogicalServer, bool, error) {
	next, changed, err := w.ServerStartWorkflow.ProjectLifecycle(operation, current)
	next.DataGenerationID = current.Record.DataGenerationID
	return next, changed, err
}

// The new generation is assigned once, when the start is dispatched. A failed
// start keeps it, because the runtime may already have written.
func TestServerStartProjectionAssignsOneGeneration(t *testing.T) {
	workflow := &ServerStartWorkflow{schemas: workflowTestSchemas(t)}
	for _, status := range []string{"known", "unknown"} {
		t.Run(status, func(t *testing.T) {
			server := store.LogicalServer{ServerID: startTestServerID, EnvironmentID: startTestEnvID, InstanceRef: json.RawMessage(startTestInstance),
				LifecycleState: protocolstate.ServerStopped, DataGenerationID: "generation-before", DataGenerationStatus: status}
			operation := startProjectionOperation("start-1")
			if next, changed := projectStart(t, workflow, operation, server); changed || next.DataGenerationID != "generation-before" {
				t.Fatalf("undispatched start changed the server: changed=%v generation=%q", changed, next.DataGenerationID)
			}

			operation.Steps[0].Status = protocolstate.StepRunning
			starting, _ := projectStart(t, workflow, operation, server)
			if starting.DataGenerationID == "" || starting.DataGenerationID == "generation-before" || starting.DataGenerationStatus != status {
				t.Fatalf("dispatched start generation = %q (%s), want a new %s generation", starting.DataGenerationID, starting.DataGenerationStatus, status)
			}
			other, _ := projectStart(t, workflow, withOperationID(operation, "start-2"), server)
			if other.DataGenerationID == starting.DataGenerationID {
				t.Fatalf("two start operations share generation %q", other.DataGenerationID)
			}

			assertStartFailureKeepsGeneration(t, workflow, operation, starting)
		})
	}
}

func assertStartFailureKeepsGeneration(t *testing.T, workflow *ServerStartWorkflow, operation store.OperationRecord, starting store.LogicalServer) {
	t.Helper()
	validating := starting
	validating.LifecycleState = protocolstate.ServerValidating
	operation.Status = protocolstate.OperationFailed
	for _, failure := range []struct {
		from store.LogicalServer
		want protocolstate.ServerState
	}{{starting, protocolstate.ServerFailed}, {validating, protocolstate.ServerDegraded}} {
		next, _ := projectStart(t, workflow, operation, failure.from)
		if next.LifecycleState != failure.want || next.DataGenerationID != starting.DataGenerationID || next.DataGenerationStatus != starting.DataGenerationStatus {
			t.Fatalf("failed start from %s = %s with %q (%s), want %s with the generation unchanged",
				failure.from.LifecycleState, next.LifecycleState, next.DataGenerationID, next.DataGenerationStatus, failure.want)
		}
	}
}

func startProjectionOperation(operationID string) store.OperationRecord {
	return store.OperationRecord{OperationID: operationID, OperationType: "server.start", Status: protocolstate.OperationRunning,
		Target: store.OperationTarget{ServerID: startTestServerID, EnvironmentID: startTestEnvID},
		Steps: []store.OperationStep{
			{StepID: startRuntimeStep, Status: protocolstate.StepPending},
			{StepID: startVerifyRuntimeStep, Status: protocolstate.StepPending},
			{StepID: startReadinessStep, Status: protocolstate.StepPending},
		}}
}

func withOperationID(operation store.OperationRecord, operationID string) store.OperationRecord {
	operation.OperationID = operationID
	return operation
}

func projectStart(t *testing.T, workflow *ServerStartWorkflow, operation store.OperationRecord, server store.LogicalServer) (store.LogicalServer, bool) {
	t.Helper()
	next, changed, err := workflow.ProjectLifecycle(operation, store.StoredLogicalServer{Record: server})
	if err != nil {
		t.Fatal(err)
	}
	return next, changed
}

// restartGenerationFixture is a stopped server with a known generation and a
// verified offline backup of it, recorded in the store as "backup-1".
type restartGenerationFixture struct {
	stop    serverStopFixture
	base    serverStartFixture
	destroy *ServerDestroyWorkflow
}

func newRestartGenerationFixture(t *testing.T) restartGenerationFixture {
	t.Helper()
	stop := newServerStopFixture(t, adapter.OutcomeCompleted, adapter.OutcomeCompleted)
	fixture := restartGenerationFixture{stop: stop, base: stop.base}
	runToSuccess(t, stop.engine, stop.operation.Record.OperationID)
	version := fixture.base.schemas.ProtocolVersion()
	if err := seedKnownDestroyGeneration(fixture.base.store, version); err != nil {
		t.Fatal(err)
	}
	seedStoredRestoreBackup(t, fixture.base.store, version, completedDestroyBackupResult(fixture.server(t)))
	profile := destroyStoredBackupProfile()
	resolver, err := NewStoredDestroyBackupResolver(fixture.base.store, fixture.base.schemas, profile)
	if err != nil {
		t.Fatal(err)
	}
	fixture.destroy, err = NewServerDestroyWorkflow(fixture.base.store, fixture.base.registry, fixture.base.schemas, profile, resolver, &testServerDestroyAuthorizer{})
	if err != nil {
		t.Fatal(err)
	}
	return fixture
}

func (f restartGenerationFixture) server(t *testing.T) store.LogicalServer {
	t.Helper()
	server, err := f.base.store.GetLogicalServer(startTestEnvID, startTestServerID)
	if err != nil {
		t.Fatal(err)
	}
	return server.Record
}

func (f restartGenerationFixture) planDestroy(t *testing.T, backupID string) error {
	t.Helper()
	_, err := f.destroy.BuildPlan(t.Context(), f.destroyOperation(backupID))
	return err
}

func (f restartGenerationFixture) destroyOperation(backupID string) store.OperationRecord {
	parameters := json.RawMessage(fmt.Sprintf(`{"expected_instance_ref":%s,"backup_profile":%q,"verified_backup_id":%q,"approval_id":%q}`,
		startTestInstance, destroyTestProfile, backupID, destroyTestApproval))
	return store.OperationRecord{
		OperationID: "destroy-again", OperationType: "server.destroy", ProtocolVersion: f.base.schemas.ProtocolVersion(),
		Target:  store.OperationTarget{ServerID: startTestServerID, EnvironmentID: startTestEnvID, InstanceRef: json.RawMessage(startTestInstance)},
		ActorID: "operator-1", IdempotencyKey: "destroy-again-key", RequestFingerprint: "sha256:" + strings.Repeat("a", 64),
		RequestSnapshot: store.RequestSnapshot{OperationType: "server.destroy", Parameters: parameters},
	}
}

// startAgain runs a second server.start to success and returns the server as
// stored at the moment the execution adapter received the start.
func (f restartGenerationFixture) startAgain(t *testing.T, definition Definition) store.LogicalServer {
	t.Helper()
	observedAt := time.Now().UTC().Format(time.RFC3339Nano)
	f.script(t, f.base.hosting, "hosting.instance.inspect", fmt.Sprintf(`{"instance_ref":%s,"state":"active","observed_at":%q}`, startTestInstance, observedAt))
	f.script(t, f.base.execution, "execution.unit.start", fmt.Sprintf(`{"unit_ref":%s,"outcome":"completed","state":"running","observed_at":%q}`, startTestUnit, observedAt))
	f.script(t, f.base.execution, "execution.unit.inspect", fmt.Sprintf(`{"unit_ref":%s,"state":"running","observed_at":%q,"runtime_id":%q}`, startTestUnit, observedAt, startTestRuntimeID))
	f.script(t, f.base.game, "game.readiness.check", f.passingReadiness(t, observedAt))

	operation := f.base.operation.Record
	operation.Steps = nil
	f.accept(t, &operation, "start-again", f.base.workflow, 61)
	var atDispatch *store.LogicalServer
	engine := f.startEngine(t, definition, func() {
		server := f.server(t)
		atDispatch = &server
	})
	runToSuccess(t, engine, operation.OperationID)
	if atDispatch == nil {
		t.Fatal("the execution adapter never received the start")
	}
	return *atDispatch
}

func (f restartGenerationFixture) stopAgain(t *testing.T) {
	t.Helper()
	observedAt := time.Now().UTC().Format(time.RFC3339Nano)
	target := fmt.Sprintf(`{"server_id":%q,"environment_id":%q,"instance_ref":%s}`, startTestServerID, startTestEnvID, startTestInstance)
	f.script(t, f.base.hosting, "hosting.instance.inspect", fmt.Sprintf(`{"instance_ref":%s,"state":"active","observed_at":%q}`, startTestInstance, observedAt))
	f.script(t, f.base.execution, "execution.unit.inspect", fmt.Sprintf(`{"unit_ref":%s,"state":"running","observed_at":%q}`, startTestUnit, observedAt))
	f.script(t, f.base.game, "game.save.request", fmt.Sprintf(`{"target":%s,"release_id":%q,"outcome":"confirmed","observed_at":%q,"saved_at":%q}`, target, startTestRelease, observedAt, observedAt))
	f.script(t, f.base.execution, "execution.unit.graceful_stop", fmt.Sprintf(`{"unit_ref":%s,"outcome":"completed","state":"stopped","observed_at":%q}`, startTestUnit, observedAt))

	operation := stopOperationRecord(f.base.schemas.ProtocolVersion(), json.RawMessage(`{}`))
	f.accept(t, &operation, "stop-again", f.stop.workflow, 62)
	runToSuccess(t, f.stop.engine, operation.OperationID)
}

func (f restartGenerationFixture) script(t *testing.T, fake *fakeadapter.Scripted, capability, output string) {
	t.Helper()
	reply := fakeadapter.Reply{Outcome: adapter.OutcomeCompleted, Output: json.RawMessage(output), ObservedAt: time.Now().UTC()}
	if err := fake.SetScript(capability, reply); err != nil {
		t.Fatal(err)
	}
}

func (f restartGenerationFixture) passingReadiness(t *testing.T, observedAt string) string {
	t.Helper()
	results := []any{}
	for _, check := range f.base.profiles.profile.RequiredChecks {
		results = append(results, map[string]any{"check_id": check.CheckID, "check_version": check.CheckVersion, "result": "pass", "observed_at": observedAt})
	}
	return string(mustJSON(map[string]any{
		"server_id": startTestServerID, "environment_id": startTestEnvID, "instance_ref": json.RawMessage(startTestInstance),
		"game_release_id": startTestRelease, "observed_at": observedAt, "runtime_id": startTestRuntimeID, "check_results": results,
	}))
}

// accept gives the operation its own identity, plans it and accepts it.
func (f restartGenerationFixture) accept(t *testing.T, operation *store.OperationRecord, operationID string, planner interface {
	BuildPlan(context.Context, store.OperationRecord) ([]store.OperationStep, error)
}, proof byte) {
	t.Helper()
	operation.OperationID, operation.IdempotencyKey = operationID, operationID+"-key"
	operation.Status, operation.CurrentStepID = "", nil
	steps, err := planner.BuildPlan(t.Context(), *operation)
	if err != nil {
		t.Fatal(err)
	}
	operation.Steps = steps
	if _, _, err := f.base.store.AcceptOperation(*operation, testProof(proof), []string{store.LogicalServerLockScope(startTestEnvID, startTestServerID)}); err != nil {
		t.Fatal(err)
	}
}

// startEngine runs server.start over the fixture's adapters and calls
// onStart when the execution adapter receives the runtime start.
func (f restartGenerationFixture) startEngine(t *testing.T, definition Definition, onStart func()) *Engine {
	t.Helper()
	registry, err := adapter.NewRegistry(f.base.schemas)
	if err != nil {
		t.Fatal(err)
	}
	for _, fake := range []adapter.Implementation{f.base.hosting, observedStartExecution{f.base.execution, onStart}, freshReadinessGame{f.base.game}} {
		if err := registry.Register(fake); err != nil {
			t.Fatal(err)
		}
	}
	definitions := NewDefinitions()
	if err := definitions.Register("server.start", definition); err != nil {
		t.Fatal(err)
	}
	engine, err := NewEngine(f.base.store, registry, f.base.schemas, definitions, &testResumeAuthorizer{}, time.Minute, 3)
	if err != nil {
		t.Fatal(err)
	}
	return engine
}

// observedStartExecution calls onStart before it answers a runtime start.
type observedStartExecution struct {
	*fakeadapter.Scripted
	onStart func()
}

func (e observedStartExecution) Invoke(ctx context.Context, request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	if request.Params.Capability == "execution.unit.start" {
		e.onStart()
	}
	return e.Scripted.Invoke(ctx, request)
}

func runToSuccess(t *testing.T, engine *Engine, operationID string) {
	t.Helper()
	completed, err := engine.Run(t.Context(), operationID)
	if err != nil || completed.Record.Status != protocolstate.OperationSucceeded {
		t.Fatalf("%s = %s, error=%s, err=%v; want succeeded", operationID, completed.Record.Status, completed.Record.Error, err)
	}
}
