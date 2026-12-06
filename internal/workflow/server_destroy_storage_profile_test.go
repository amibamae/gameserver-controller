package workflow

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const otherDestroyBackupProfile = "other-verified-storage"

func TestServerDestroyRefusesBackupOutsideServerStorageProfile(t *testing.T) {
	fixture := newServerDestroyFixture(t)
	operation := fixture.operation.Record
	parameters := destroyR3Parameters()
	parameters.BackupProfile = otherDestroyBackupProfile
	request, err := json.Marshal(parameters)
	if err != nil {
		t.Fatal(err)
	}
	operation.RequestSnapshot.Parameters = request
	fixture.backups.backup.StorageProfile = parameters.BackupProfile
	approvals := fixture.authorizer.calls

	ctx := context.Background()
	steps, err := fixture.workflow.BuildPlan(ctx, operation)
	if err == nil || err.Error() != destroyR3BackupMismatch || len(steps) != 0 {
		t.Errorf("BuildPlan with another storage profile returned %d steps, error %v", len(steps), err)
	}
	err = fixture.workflow.CheckPreconditions(ctx, operation, operation.Steps[0])
	if err == nil || err.Error() != destroyR3BackupMismatch {
		t.Errorf("CheckPreconditions with another storage profile returned %v, want %q", err, destroyR3BackupMismatch)
	}
	if fixture.authorizer.calls != approvals {
		t.Errorf("approval checked %d times for a backup outside the server's storage profile", fixture.authorizer.calls-approvals)
	}
}

func TestRecoveredDestroyDoesNotDispatchWithBackupOutsideServerStorageProfile(t *testing.T) {
	ctx := context.Background()
	fixture := newServerDestroyFixture(t)
	persistLegacyDestroyForOtherProfile(t, &fixture)
	id := fixture.operation.Record.OperationID
	approvals := fixture.authorizer.calls
	engine := recoverLegacyDestroy(t, fixture)
	stored, err := engine.Run(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	want := destroyFaultState{Operation: protocolstate.OperationNeedsOperator, ErrorCode: "core.safety.precondition_unmet",
		Lifecycle: protocolstate.ServerStopped, Capacity: store.CapacityActive}
	if got := destroyFaultSnapshot(t, fixture); got != want {
		t.Errorf("recovered destroy = %+v, want %+v", got, want)
	}
	if step := operationStep(stored.Record, destroyProviderStep); step.Status != protocolstate.StepPending || step.Attempt != 0 {
		t.Errorf("provider destroy step = %s/%d, want pending/0", step.Status, step.Attempt)
	}
	if fixture.authorizer.calls != approvals {
		t.Errorf("recovery checked approval for a backup outside the server's storage profile")
	}
}

func recoverLegacyDestroy(t *testing.T, fixture serverDestroyFixture) *Engine {
	t.Helper()
	definitions := NewDefinitions()
	if err := definitions.Register("server.destroy", fixture.workflow); err != nil {
		t.Fatal(err)
	}
	engine, err := NewEngine(fixture.base.store, fixture.base.registry, fixture.base.schemas, definitions, &testResumeAuthorizer{}, time.Minute, 3)
	if err != nil {
		t.Fatal(err)
	}
	id := fixture.operation.Record.OperationID
	recovered, err := engine.Recover(context.Background())
	if err != nil || len(recovered) != 1 || recovered[0].Record.OperationID != id {
		t.Fatalf("recovered %d operations, error %v; want legacy operation %s", len(recovered), err, id)
	}
	if step := operationStep(recovered[0].Record, destroyProviderStep); step.Status != protocolstate.StepPending || step.Attempt != 0 {
		t.Fatalf("recovered provider destroy step = %s/%d, want pending/0", step.Status, step.Attempt)
	}
	return engine
}

func persistLegacyDestroyForOtherProfile(t *testing.T, fixture *serverDestroyFixture) {
	t.Helper()
	accepted := fixture.operation
	cancelled := accepted.Record
	cancelled.Status = protocolstate.OperationCancelled
	if _, err := fixture.base.store.UpdateOperation(accepted.Revision, cancelled); err != nil {
		t.Fatal(err)
	}
	legacy := accepted.Record
	legacy.OperationID = "legacy-cross-profile-destroy"
	legacy.IdempotencyKey = legacy.OperationID
	parameters := destroyR3Parameters()
	parameters.BackupProfile = otherDestroyBackupProfile
	legacy.RequestSnapshot.Parameters = mustMarshal(t, parameters)
	lock := store.LogicalServerLockScope(startTestEnvID, startTestServerID)
	stored, _, err := fixture.base.store.AcceptOperation(legacy, testProof(55), []string{lock})
	if err != nil {
		t.Fatal(err)
	}
	fixture.operation = stored
	fixture.backups.backup.StorageProfile = otherDestroyBackupProfile
	// Let the read-only inspections complete as they would under the old guard.
	// The new engine below must read the unchanged server from the real store.
	fixture.workflow.servers = &destroyStoreOverride{BoltStore: fixture.base.store, server: func(server store.StoredLogicalServer) store.StoredLogicalServer {
		server.Record.StorageProfile = otherDestroyBackupProfile
		return server
	}}
	scriptDestroyFault(t, *fixture, completedDestroyReply(), destroyInspection{state: "active"}, destroyInspection{state: "destroyed"})
	advanceDestroyThroughInspections(t, *fixture)
	fixture.workflow.servers = fixture.base.store
}
