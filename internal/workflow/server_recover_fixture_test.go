package workflow

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// This file builds the server.recover component fixture: a ready server on
// one exact instance, scripted hosting, execution, Paper and Velocity
// adapters that record one shared call order, and the durable engine.

const (
	recoverTestBackend    = "paper-start-test"
	recoverTestProxy      = "integration.velocity"
	recoverTestOldRuntime = startTestRuntimeID
	recoverTestNewRuntime = "paper-runtime-start-test-002"
	recoverTestHealthID   = "paper.log-health"
	recoverTestTTL        = 5 * time.Minute
)

var recoverTestTarget = `{"server_id":"start-test","environment_id":"staging","instance_ref":` + startTestInstance + `}`

var recoverTestProxyTarget = `{"server_id":"start-test","environment_id":"staging","backend_id":"paper-start-test","instance_ref":` + startTestInstance + `}`

var recoverTestChecks = []ReadinessRequirement{
	{CheckID: "paper.startup-complete", CheckVersion: "1"},
	{CheckID: "paper.world-loaded", CheckVersion: "2"},
	{CheckID: "paper.players-joinable", CheckVersion: "1"},
}

// callLog records the capability of every adapter call in order.
type callLog struct {
	mu    sync.Mutex
	calls []string
}

func (l *callLog) add(capability string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, capability)
}

func (l *callLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.calls...)
}

// count returns how many recorded calls used capability.
func (l *callLog) count(capability string) int {
	total := 0
	for _, call := range l.snapshot() {
		if call == capability {
			total++
		}
	}
	return total
}

// recordingAdapter logs each call before delegating and runs after, when
// set, once the call returns.
type recordingAdapter struct {
	inner adapter.Implementation
	log   *callLog
	after func(capability string)
	// failWhenDone returns the context error of a call whose context ended.
	failWhenDone bool
}

func (r *recordingAdapter) Descriptor() adapter.Descriptor { return r.inner.Descriptor() }

func (r *recordingAdapter) Invoke(ctx context.Context, request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	r.log.add(request.Params.Capability)
	response, err := r.inner.Invoke(ctx, request)
	now := time.Now().UTC()
	response.Result.Output = bytes.ReplaceAll(response.Result.Output, []byte(recoverNow), []byte(now.Format(time.RFC3339Nano)))
	if !response.Result.ObservedAt.IsZero() {
		response.Result.ObservedAt = now
	}
	if r.after != nil {
		r.after(request.Params.Capability)
	}
	if r.failWhenDone && ctx.Err() != nil {
		return adapter.InvokeResponse{}, ctx.Err()
	}
	return response, err
}

// stampedReadinessGame stamps every readiness observation with readinessAt,
// the time a Paper adapter would evaluate its checks.
type stampedReadinessGame struct {
	*fakeadapter.Scripted
	readinessAt func() time.Time
}

func (g *stampedReadinessGame) Invoke(ctx context.Context, request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	response, err := g.Scripted.Invoke(ctx, request)
	if err != nil || request.Params.Capability != "game.readiness.check" || len(response.Result.Output) == 0 {
		return response, err
	}
	response.Result.Output, err = stampReadinessObservation(response.Result.Output, g.readinessAt())
	return response, err
}

type staticRecoverProfileResolver struct {
	profile ServerRecoverProfile
	err     error
}

func (r *staticRecoverProfileResolver) ResolveServerRecover(context.Context, store.LogicalServer) (ServerRecoverProfile, error) {
	return r.profile, r.err
}

type recoverFixture struct {
	path      string
	store     *store.BoltStore
	schemas   *schemaregistry.Registry
	registry  *adapter.Registry
	log       *callLog
	hosting   *fakeadapter.Scripted
	execution *fakeadapter.Scripted
	game      *fakeadapter.Scripted
	proxy     *fakeadapter.Scripted
	recorders map[string]*recordingAdapter
	stamped   *stampedReadinessGame
	profiles  *staticRecoverProfileResolver
	workflow  *ServerRecoverWorkflow
	operation store.OperationRecord
}

func recoverTestCapability(name, version, stem string, mutating bool, schemaVersion string) adapter.Capability {
	return adapter.Capability{Name: name, Version: version, Mutating: mutating,
		InputSchemaURI:  "urn:gameserver-controller:" + schemaVersion + ":" + stem + "-input",
		OutputSchemaURI: "urn:gameserver-controller:" + schemaVersion + ":" + stem + "-output", RequiredPermissions: []string{}}
}

func recoverTestDescriptor(id string, category adapter.Category, version string, capabilities ...adapter.Capability) adapter.Descriptor {
	return adapter.Descriptor{AdapterID: id, Category: category, DisplayName: id, ImplementationVersion: "test-1",
		ProtocolVersions: []string{version}, ContractVersions: []string{"1"}, RequiredPermissions: []string{}, Capabilities: capabilities}
}

func recoverTestGameReadiness(version string) adapter.Capability {
	readiness := recoverTestCapability("game.readiness.check", "2", "game:readiness-check", false, version)
	declarations := make([]any, len(recoverTestChecks))
	for i, check := range recoverTestChecks {
		declarations[i] = map[string]any{"check_id": check.CheckID, "check_version": check.CheckVersion}
	}
	readiness.Constraints = map[string]any{"readiness_check_sets": []any{map[string]any{
		"game_release_id": startTestRelease, "environment_ids": []string{startTestEnvID},
		"readiness_check_set_id": startTestSetID, "required_checks": declarations,
	}}}
	return readiness
}

// newRecoverFixture builds a ready server and an accepted server.recover
// operation whose adapters are scripted for the happy path.
func newRecoverFixture(t *testing.T) *recoverFixture {
	t.Helper()
	schemas := workflowTestSchemas(t)
	version := schemas.ProtocolVersion()
	f := &recoverFixture{schemas: schemas, log: &callLog{}, recorders: map[string]*recordingAdapter{}}
	f.hosting = fakeadapter.New(recoverTestDescriptor("hosting.fake", adapter.CategoryHosting, version,
		recoverTestCapability("hosting.instance.inspect", "1", "hosting:instance-inspect", false, version),
		recoverTestCapability("hosting.instance.create", "1", "hosting:instance-create", true, version),
		recoverTestCapability("hosting.instance.destroy", "1", "hosting:instance-destroy", true, version)))
	f.execution = fakeadapter.New(recoverTestDescriptor("execution.fake", adapter.CategoryExecution, version,
		recoverTestCapability("execution.unit.inspect", "2", "execution:systemd-unit-inspect", false, version),
		recoverTestCapability("execution.unit.restart", "1", "execution:systemd-unit-restart", true, version)))
	f.game = fakeadapter.New(recoverTestDescriptor("game.paper", adapter.CategoryGame, version,
		recoverTestCapability("game.health.check", "1", "game:health-check", false, version),
		recoverTestCapability("game.save.request", "1", "game:save-request", true, version),
		recoverTestGameReadiness(version)))
	f.proxy = fakeadapter.New(recoverTestDescriptor(recoverTestProxy, adapter.CategoryIntegration, version,
		recoverTestCapability("integration.proxy.backend.drain", "1", "integrations:proxy-backend-drain", true, version),
		recoverTestCapability("integration.proxy.backend.register", "1", "integrations:proxy-backend-register", true, version)))
	f.stamped = &stampedReadinessGame{Scripted: f.game, readinessAt: func() time.Time { return time.Now().UTC() }}
	f.registerAdapters(t, map[string]adapter.Implementation{
		"hosting.fake": f.hosting, "execution.fake": f.execution, "game.paper": f.stamped, recoverTestProxy: f.proxy,
	})
	f.openStore(t, filepath.Join(t.TempDir(), "controller.db"))
	seedReadyRecoverServer(t, f.store, version)
	f.profiles = &staticRecoverProfileResolver{profile: recoverTestProfile()}
	f.workflow = f.newWorkflow(t, f.store)
	f.scriptHappyPath(t)
	f.operation = recoverOperationRecord(version, "recover-operation", 51)
	return f
}

func (f *recoverFixture) registerAdapters(t *testing.T, adapters map[string]adapter.Implementation) {
	t.Helper()
	registry, err := adapter.NewRegistry(f.schemas)
	if err != nil {
		t.Fatal(err)
	}
	for id, implementation := range adapters {
		recorder := &recordingAdapter{inner: implementation, log: f.log}
		f.recorders[id] = recorder
		if err := registry.Register(recorder); err != nil {
			t.Fatal(err)
		}
	}
	f.registry = registry
}

func (f *recoverFixture) openStore(t *testing.T, path string) {
	t.Helper()
	opened, err := store.OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = opened.Close() })
	f.path, f.store = path, opened
}

func (f *recoverFixture) newWorkflow(t *testing.T, servers *store.BoltStore) *ServerRecoverWorkflow {
	t.Helper()
	workflow, err := NewServerRecoverWorkflow(ServerRecoverConfig{
		Servers: servers, Adapters: f.registry, Schemas: f.schemas, Profiles: f.profiles, Budget: servers, AssertionTTL: recoverTestTTL,
	})
	if err != nil {
		t.Fatal(err)
	}
	return workflow
}

func recoverTestProfile() ServerRecoverProfile {
	return ServerRecoverProfile{
		GameAdapterID: "game.paper", ExecutionAdapterID: "execution.fake", ProxyAdapterID: recoverTestProxy,
		GameReleaseID: startTestRelease, UnitRef: json.RawMessage(startTestUnit), BackendID: recoverTestBackend,
		HealthCheckIDs: []string{recoverTestHealthID}, ReadinessCheckSetID: startTestSetID, RequiredChecks: recoverTestChecks,
		GracePeriodSeconds: 60, Budget: store.RecoveryBudgetPolicy{MaxAttempts: 2, Window: time.Hour, Cooldown: 10 * time.Minute},
	}
}

func recoverOperationRecord(version, operationID string, fingerprint byte) store.OperationRecord {
	return store.OperationRecord{
		OperationID: operationID, OperationType: "server.recover", ProtocolVersion: version,
		Target:  store.OperationTarget{ServerID: startTestServerID, EnvironmentID: startTestEnvID, InstanceRef: json.RawMessage(startTestInstance)},
		ActorID: "operator-1", IdempotencyKey: operationID + "-key",
		RequestFingerprint: "sha256:" + strings.Repeat(fmt.Sprintf("%02x", fingerprint), 32),
		RequestSnapshot: store.RequestSnapshot{OperationType: "server.recover",
			Parameters: json.RawMessage(`{"expected_instance_ref":` + startTestInstance + `}`)},
	}
}

// accept plans and durably accepts the fixture operation under the
// server's lock.
func (f *recoverFixture) accept(t *testing.T) store.StoredOperation {
	t.Helper()
	steps, err := f.workflow.BuildPlan(context.Background(), f.operation)
	if err != nil {
		t.Fatal(err)
	}
	operation := f.operation
	operation.Steps = steps
	accepted, _, err := f.store.AcceptOperation(operation, testProof(51), []string{store.LogicalServerLockScope(startTestEnvID, startTestServerID)})
	if err != nil {
		t.Fatal(err)
	}
	return accepted
}

func (f *recoverFixture) engine(t *testing.T, operations store.OperationStore, workflow *ServerRecoverWorkflow) *Engine {
	t.Helper()
	definitions := NewDefinitions()
	if err := definitions.Register("server.recover", workflow); err != nil {
		t.Fatal(err)
	}
	engine, err := NewEngine(operations, f.registry, f.schemas, definitions, &testResumeAuthorizer{}, time.Minute, 3)
	if err != nil {
		t.Fatal(err)
	}
	return engine
}

// run accepts the operation and runs it to a settled state.
func (f *recoverFixture) run(t *testing.T) store.StoredOperation {
	t.Helper()
	accepted := f.accept(t)
	settled, err := f.engine(t, f.store, f.workflow).Run(context.Background(), accepted.Record.OperationID)
	if err != nil {
		t.Fatalf("run server.recover: %v", err)
	}
	return settled
}

func (f *recoverFixture) storedOperation(t *testing.T) store.OperationRecord {
	t.Helper()
	stored, err := f.store.GetOperation(f.operation.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	return stored.Record
}

func (f *recoverFixture) server(t *testing.T) store.LogicalServer {
	t.Helper()
	stored, err := f.store.GetLogicalServer(startTestEnvID, startTestServerID)
	if err != nil {
		t.Fatal(err)
	}
	return stored.Record
}

// seedReadyRecoverServer seeds a defined, provisioned server and moves it
// from stopped to ready through a placeholder start operation.
func seedReadyRecoverServer(t *testing.T, operations *store.BoltStore, version string) {
	t.Helper()
	if err := seedStoppedStartTestServer(operations, version); err != nil {
		t.Fatal(err)
	}
	seedLifecycleTransitions(t, operations, version, "recover-test-start",
		protocolstate.ServerStarting, protocolstate.ServerValidating, protocolstate.ServerReady)
}

// seedLifecycleTransitions moves the server through states under one
// placeholder operation and then settles that operation, releasing the lock.
func seedLifecycleTransitions(t *testing.T, operations *store.BoltStore, version, operationID string, states ...protocolstate.ServerState) {
	t.Helper()
	seed := store.OperationRecord{
		OperationID: operationID, OperationType: "server.start", ProtocolVersion: version,
		Target: store.OperationTarget{ServerID: startTestServerID, EnvironmentID: startTestEnvID}, ActorID: "operator-1", IdempotencyKey: operationID + "-key",
		RequestFingerprint: "sha256:" + fmt.Sprintf("%064x", sha256.Sum256([]byte(operationID))),
		RequestSnapshot:    store.RequestSnapshot{OperationType: "server.start", Parameters: json.RawMessage(`{}`)},
		Steps:              []store.OperationStep{{StepID: "start-placeholder", StepType: "execution.unit.start", Status: protocolstate.StepPending, Input: json.RawMessage(`{}`)}},
	}
	digest := sha256.Sum256([]byte(operationID))
	accepted, _, err := operations.AcceptOperation(seed, testProof(100+digest[0]%100), []string{store.LogicalServerLockScope(startTestEnvID, startTestServerID)})
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range states {
		seedServerState(t, operations, accepted.Record.OperationID, state)
	}
	current, err := operations.GetOperation(accepted.Record.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	current.Record.Status = protocolstate.OperationFailed
	current.Record.Error = json.RawMessage(`{"code":"test.seed_complete"}`)
	if _, err := operations.UpdateOperation(current.Revision, current.Record); err != nil {
		t.Fatal(err)
	}
}

func seedServerState(t *testing.T, operations *store.BoltStore, operationID string, state protocolstate.ServerState) {
	t.Helper()
	server, err := operations.GetLogicalServer(startTestEnvID, startTestServerID)
	if err != nil {
		t.Fatal(err)
	}
	operation, err := operations.GetOperation(operationID)
	if err != nil {
		t.Fatal(err)
	}
	if operation.Record.Status == protocolstate.OperationPending {
		operation.Record.Status = protocolstate.OperationRunning
	}
	next := server.Record
	next.LifecycleState = state
	next.DesiredState = "running"
	if _, _, err := operations.UpdateOperationAndLogicalServer(operation.Revision, operation.Record, server.Revision, next); err != nil {
		t.Fatalf("seed server state %s: %v", state, err)
	}
}
