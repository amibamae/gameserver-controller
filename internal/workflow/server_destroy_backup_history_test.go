package workflow

import (
	"slices"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/simulation"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const (
	restartedSinceBackupError = "the server was started after the verified backup was captured; server.destroy needs an offline backup from after the last start"
	backupCaptureMissingError = "the server's lifecycle history does not record the capture of the verified backup"
)

func TestBackupFollowsLastStart(t *testing.T) {
	backup, start, later := backupHistory("backup-1"), startHistory("server.start"), backupHistory("backup-2")
	resumed := backupHistory("backup-1")
	resumed[1].ToState = protocolstate.ServerStarting
	for _, test := range []struct {
		name    string
		events  []store.LogicalServerStateEvent
		wantErr string
	}{
		{name: "backup of a stopped server", events: backup},
		{name: "start before the backup", events: slices.Concat(start, backup)},
		{name: "another backup after it", events: slices.Concat(backup, later)},
		{name: "start after the backup", events: slices.Concat(backup, start), wantErr: restartedSinceBackupError},
		{name: "start dispatched but not finished", events: slices.Concat(backup, start[:1]), wantErr: restartedSinceBackupError},
		{name: "restart by another operation type", events: slices.Concat(backup, startHistory("server.recover")), wantErr: restartedSinceBackupError},
		{name: "start between it and a later backup", events: slices.Concat(backup, start, later), wantErr: restartedSinceBackupError},
		{name: "backup resumed the server", events: resumed, wantErr: restartedSinceBackupError},
		{name: "no history", wantErr: backupCaptureMissingError},
		{name: "only another backup", events: later, wantErr: backupCaptureMissingError},
		{name: "backup events without the capture", events: backup[1:], wantErr: backupCaptureMissingError},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := backupFollowsLastStart(test.events, "backup-1")
			if (err == nil) != (test.wantErr == "") || (err != nil && err.Error() != test.wantErr) {
				t.Fatalf("error = %v, want %q", err, test.wantErr)
			}
		})
	}
}

// backupHistory is what an offline backup of a stopped server records.
func backupHistory(operationID string) []store.LogicalServerStateEvent {
	return []store.LogicalServerStateEvent{
		{OperationID: operationID, OperationType: "server.backup", FromState: protocolstate.ServerStopped, ToState: protocolstate.ServerBackingUp},
		{OperationID: operationID, OperationType: "server.backup", FromState: protocolstate.ServerBackingUp, ToState: protocolstate.ServerStopped},
	}
}

// startHistory is what a start and the next stop record.
func startHistory(operationType string) []store.LogicalServerStateEvent {
	return []store.LogicalServerStateEvent{
		{OperationID: "start-1", OperationType: operationType, FromState: protocolstate.ServerStopped, ToState: protocolstate.ServerStarting},
		{OperationID: "start-1", OperationType: operationType, FromState: protocolstate.ServerStarting, ToState: protocolstate.ServerValidating},
		{OperationID: "start-1", OperationType: operationType, FromState: protocolstate.ServerValidating, ToState: protocolstate.ServerReady},
		{OperationID: "stop-1", OperationType: "server.stop", FromState: protocolstate.ServerReady, ToState: protocolstate.ServerStopping},
		{OperationID: "stop-1", OperationType: "server.stop", FromState: protocolstate.ServerStopping, ToState: protocolstate.ServerStopped},
	}
}

// An upgrade can meet a destroy that the older controller accepted with a
// backup from before a start. Nothing has been destroyed yet, so the new
// check must stop it before the provider call.
func TestDestroyAcceptedBeforeTheHistoryCheckIsNotDispatched(t *testing.T) {
	fixture := acceptStaleDestroyWithoutHistoryCheck(t)
	scriptDestroyFault(t, fixture, completedDestroyReply(), destroyInspection{state: "active"}, destroyInspection{state: "destroyed"})
	advanceDestroyThroughInspections(t, fixture)

	assertUpgradedDestroy(t, fixture, destroyFaultState{Operation: protocolstate.OperationNeedsOperator, ErrorCode: "core.safety.precondition_unmet",
		Lifecycle: protocolstate.ServerStopped, Capacity: store.CapacityActive})
}

// Once the provider has destroyed the instance, the remaining steps only
// confirm it. They must finish, or the server lock and VM slot stay held.
func TestDestroyDispatchedBeforeTheHistoryCheckStillCompletes(t *testing.T) {
	fixture := acceptStaleDestroyWithoutHistoryCheck(t)
	scriptDestroyFault(t, fixture, fakeadapter.Reply{Err: simulation.ErrTimeout},
		destroyInspection{state: "active"}, destroyInspection{state: "destroyed"}, destroyInspection{state: "destroyed"})
	advanceDestroyThroughInspections(t, fixture)
	dispatched, err := fixture.engine.Advance(t.Context(), fixture.operation.Record.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if step := operationStep(dispatched.Record, destroyProviderStep); step.Attempt != 1 || step.Status == protocolstate.StepSucceeded {
		t.Fatalf("provider destroy step = %s/%d, want one dispatch with an unknown outcome", step.Status, step.Attempt)
	}

	assertUpgradedDestroy(t, fixture, destroyFaultState{Operation: protocolstate.OperationSucceeded, DestroyCalls: 1,
		Lifecycle: protocolstate.ServerDestroyed, Capacity: store.CapacityDestroyed})
}

// acceptStaleDestroyWithoutHistoryCheck backs up a stopped server, restarts
// and stops it as the older controller did, and accepts a destroy that names
// the earlier backup. The workflow sees a history without the restart, which
// stands in for a controller that did not look at it.
func acceptStaleDestroyWithoutHistoryCheck(t *testing.T) serverDestroyFixture {
	t.Helper()
	restarted := newRestartGenerationFixture(t)
	restarted.startAgain(t, generationKeepingStart{restarted.base.workflow})
	restarted.stopAgain(t)
	workflow, base := restarted.destroy, restarted.base
	workflow.servers = &destroyStoreOverride{BoltStore: base.store, server: func(server store.StoredLogicalServer) store.StoredLogicalServer {
		server.Record.LifecycleEvents = backupHistory("backup-1")
		return server
	}}
	operation := restarted.destroyOperation("backup-1")
	restarted.accept(t, &operation, operation.OperationID, workflow, 64)
	accepted, err := base.store.GetOperation(operation.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	return serverDestroyFixture{base: base, workflow: workflow, engine: newDestroyTestEngine(t, base, workflow), operation: accepted}
}

// assertUpgradedDestroy continues the operation with a new engine that reads
// the real history.
func assertUpgradedDestroy(t *testing.T, fixture serverDestroyFixture, want destroyFaultState) {
	t.Helper()
	fixture.workflow.servers = fixture.base.store
	engine := newDestroyTestEngine(t, fixture.base, fixture.workflow)
	if _, err := engine.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Run(t.Context(), fixture.operation.Record.OperationID); err != nil {
		t.Fatal(err)
	}
	if got := destroyFaultSnapshot(t, fixture); got != want {
		t.Fatalf("upgraded destroy = %+v, want %+v", got, want)
	}
}
