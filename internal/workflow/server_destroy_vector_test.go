package workflow

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

// gameNativeDestroyVector is the published conformance vector
// safety.destroy.blocked-game-native-backup (requirement L135).
type gameNativeDestroyVector struct {
	FixtureID    string `json:"fixture_id"`
	Contract     string `json:"contract"`
	InitialState struct {
		LifecycleState       string `json:"lifecycle_state"`
		DataGenerationID     string `json:"data_generation_id"`
		DataGenerationStatus string `json:"data_generation_status"`
		Backup               struct {
			Verified         bool   `json:"verified"`
			DataGenerationID string `json:"data_generation_id"`
			ConsistencyMode  string `json:"consistency_mode"`
		} `json:"backup"`
	} `json:"initial_state"`
	RequestedAction string `json:"requested_action"`
	Expected        struct {
		Accepted             *bool  `json:"accepted"`
		ErrorCode            string `json:"error_code"`
		ProviderDestroyCalls *int   `json:"provider_destroy_calls"`
		LogicalServerState   string `json:"logical_server_state"`
	} `json:"expected"`
}

func loadGameNativeDestroyVector(t *testing.T) gameNativeDestroyVector {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "protocol", "conformance", "test-vectors", "backup-game-native-blocks-destroy.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vector gameNativeDestroyVector
	if err := json.Unmarshal(raw, &vector); err != nil {
		t.Fatal(err)
	}
	if vector.FixtureID != "safety.destroy.blocked-game-native-backup" || vector.Contract != "server.destroy" || vector.RequestedAction != "destroy" {
		t.Fatalf("vector identity = %q/%q/%q", vector.FixtureID, vector.Contract, vector.RequestedAction)
	}
	if vector.Expected.Accepted == nil || vector.Expected.ProviderDestroyCalls == nil {
		t.Fatal("vector expected must declare accepted and provider_destroy_calls")
	}
	if vector.Expected.ErrorCode != "core.safety.backup_recovery_only" {
		t.Fatalf("vector error_code = %q, want core.safety.backup_recovery_only", vector.Expected.ErrorCode)
	}
	return vector
}

// newGameNativeDestroyFixture maps the vector onto the real server.destroy
// fixture: the seeded server is stopped on a known generation, and the
// resolver returns the vector's backup for that same generation. The vector's
// generation IDs are synthetic, so only their equality is carried over.
func newGameNativeDestroyFixture(t *testing.T, vector gameNativeDestroyVector) serverDestroyFixture {
	t.Helper()
	state := vector.InitialState
	if state.Backup.DataGenerationID != state.DataGenerationID || state.DataGenerationStatus != "known" {
		t.Fatalf("vector backup generation %q does not equal the known current generation %q", state.Backup.DataGenerationID, state.DataGenerationID)
	}
	fixture := newServerDestroyFixture(t)
	requireDestroyVectorServerState(t, fixture, state.LifecycleState)
	fixture.backups.backup.ConsistencyMode = state.Backup.ConsistencyMode
	fixture.backups.backup.IntegrityVerified = state.Backup.Verified
	fixture.backups.backup.DataGenerationID = destroyTestGeneration
	return fixture
}

// requireDestroyVectorOutcome checks the vector's expected provider calls and
// logical server state, and that no approval was checked.
func requireDestroyVectorOutcome(t *testing.T, fixture serverDestroyFixture, vector gameNativeDestroyVector) {
	t.Helper()
	if got := destroyProviderCalls(fixture); got != *vector.Expected.ProviderDestroyCalls {
		t.Fatalf("provider destroy calls = %d, want %d", got, *vector.Expected.ProviderDestroyCalls)
	}
	if fixture.authorizer.calls != 0 {
		t.Fatalf("approval was checked %d times for a backup that cannot authorize destruction", fixture.authorizer.calls)
	}
	requireDestroyVectorServerState(t, fixture, vector.Expected.LogicalServerState)
}

func requireDestroyVectorServerState(t *testing.T, fixture serverDestroyFixture, want string) {
	t.Helper()
	server, err := fixture.base.store.GetLogicalServer(startTestEnvID, startTestServerID)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(server.Record.LifecycleState); got != want {
		t.Fatalf("logical server state = %q, want %q", got, want)
	}
}

func destroyProviderCalls(fixture serverDestroyFixture) int {
	calls := 0
	for _, call := range fixture.base.hosting.Calls() {
		if call.Params.Capability == "hosting.instance.destroy" {
			calls++
		}
	}
	return calls
}

// TestServerDestroyPlanningMatchesTheGameNativeVector drives the real planner
// with the published vector. "accepted" in the vector means operation
// acceptance: acceptance.Service.Accept calls BuildPlan before it persists an
// operation, so a BuildPlan error is a refusal before acceptance. The vector
// expects core.safety.backup_recovery_only, but BuildPlan returns a plain
// error without a protocol code, so its message is pinned here instead.
// Mapping the refusal to the registered code is a runtime gap reported to Codex.
func TestServerDestroyPlanningMatchesTheGameNativeVector(t *testing.T) {
	vector := loadGameNativeDestroyVector(t)
	fixture := newGameNativeDestroyFixture(t, vector)
	fixture.authorizer.calls = 0

	_, err := fixture.workflow.BuildPlan(context.Background(), fixture.operation.Record)
	if accepted := err == nil; accepted != *vector.Expected.Accepted {
		t.Fatalf("BuildPlan accepted = %t (err=%v), want %t", accepted, err, *vector.Expected.Accepted)
	}
	requireDestroyOfflineRefusal(t, "BuildPlan", err)
	requireDestroyVectorOutcome(t, fixture, vector)
}

// TestServerDestroyEngineRunMatchesTheGameNativeVector covers an operation
// that was accepted with an offline backup but whose backup resolves as
// game-native when the engine runs: the per-step precondition refuses before
// any adapter dispatch, and the operation stops for an operator. The engine
// records core.safety.precondition_unmet, not the vector's
// core.safety.backup_recovery_only; that runtime gap is reported to Codex, and
// this test pins today's behaviour so the change is visible when it lands.
func TestServerDestroyEngineRunMatchesTheGameNativeVector(t *testing.T) {
	vector := loadGameNativeDestroyVector(t)
	fixture := newGameNativeDestroyFixture(t, vector)
	fixture.authorizer.calls = 0
	operation := fixture.operation.Record

	err := fixture.workflow.CheckPreconditions(context.Background(), operation, operation.Steps[0])
	requireDestroyOfflineRefusal(t, "CheckPreconditions", err)
	stopped, err := fixture.engine.Run(context.Background(), operation.OperationID)
	if err != nil {
		t.Fatalf("engine run: %v", err)
	}
	if stopped.Record.Status != protocolstate.OperationNeedsOperator {
		t.Fatalf("operation status = %s, want needs_operator", stopped.Record.Status)
	}
	var protocolErr struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(stopped.Record.Error, &protocolErr); err != nil || protocolErr.Code != "core.safety.precondition_unmet" {
		t.Fatalf("operation error = %s (%v), want core.safety.precondition_unmet", stopped.Record.Error, err)
	}
	for _, step := range stopped.Record.Steps {
		if step.Attempt != 0 {
			t.Fatalf("step %q was dispatched %d times", step.StepID, step.Attempt)
		}
	}
	requireDestroyVectorOutcome(t, fixture, vector)
}
