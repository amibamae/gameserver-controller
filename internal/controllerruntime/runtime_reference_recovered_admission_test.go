package controllerruntime

import (
	"context"
	"errors"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/authkey"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

func TestReferenceControllerRestoresPendingProvisionLockBeforeAdmission(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("reference process adapters require Unix executable file modes")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	f := prepareReferenceFixture(t)
	id := acceptReferenceProvisionWithoutRunning(t, ctx, f)
	controller := f.openConfig(t, f.configText(t, false)+referenceOptOutServerYAML())
	cleanupReferenceController(t, controller)

	assertRecoveredProvisionStillOwnsAdmission(t, ctx, controller, id)
	other := acceptUnrelatedReferenceDefinition(t, ctx, controller)
	assertReferenceCalls(t, f.dir, "hosting", []string{})
	assertReferenceCalls(t, f.dir, "execution", []string{})
	assertReferenceCalls(t, f.dir, "game", []string{})

	// No client replay is needed to discover the original pending request.
	controller.StartRunner(ctx, nil)
	finished := waitReferenceOperation(t, ctx, controller, id)
	assertReferenceReady(t, controller, finished)
	assertReferenceProvisionRanOnce(t, controller, f.dir, finished)
	waitReferenceOperation(t, ctx, controller, other)
}

func assertRecoveredProvisionStillOwnsAdmission(t *testing.T, ctx context.Context, controller *Runtime, id string) {
	t.Helper()
	initial, err := controller.Store.GetOperation(id)
	if err != nil {
		t.Fatal(err)
	}
	if initial.Record.Status != protocolstate.OperationPending {
		t.Fatalf("first operation is %s on restart, want pending", initial.Record.Status)
	}
	assertReferenceLock(t, controller.Store, id)
	competing := referenceRecoveryAdmission{server: referenceServer, operation: "server.provision", parameters: referenceProvisionRequest()}
	accepted, replayed, err := competing.submit(t, ctx, controller)
	if !errors.Is(err, store.ErrResourceConflict) || replayed || accepted.Record.OperationID != "" {
		t.Fatalf("competing request = %q, replayed %v, %v; want durable resource conflict", accepted.Record.OperationID, replayed, err)
	}
	after, err := controller.Store.GetOperation(id)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(initial, after) {
		t.Fatal("competing request changed the stored operation or its revision")
	}
	assertReferenceLock(t, controller.Store, id)
}

func acceptUnrelatedReferenceDefinition(t *testing.T, ctx context.Context, controller *Runtime) string {
	t.Helper()
	input := referenceDefinition()
	input["server_id"] = referenceOptOutServer
	unrelated := referenceRecoveryAdmission{server: referenceOptOutServer, operation: "server.define", parameters: input}
	accepted, replayed, err := unrelated.submit(t, ctx, controller)
	if err != nil || replayed || accepted.Record.Status != protocolstate.OperationPending {
		t.Fatalf("unrelated request = %s, replayed %v, %v; want a new pending define", accepted.Record.Status, replayed, err)
	}
	return accepted.Record.OperationID
}

type referenceRecoveryAdmission struct {
	server     string
	operation  string
	parameters referenceDocument
}

func (a referenceRecoveryAdmission) submit(t *testing.T, ctx context.Context, controller *Runtime) (store.StoredOperation, bool, error) {
	t.Helper()
	record := store.OperationRecord{
		OperationType:   a.operation,
		Target:          store.OperationTarget{ServerID: a.server, EnvironmentID: referenceEnvironment},
		RequestSnapshot: store.RequestSnapshot{OperationType: a.operation, Parameters: referenceJSON(t, a.parameters)},
	}
	principal := authkey.Principal{
		KeyID: "restart-contender", ActorID: "restart-contender",
		Scopes: []authkey.Scope{{Permission: a.operation, Environment: referenceEnvironment, Resource: a.server}},
	}
	return controller.Accept(ctx, principal, "different-key-"+a.operation, record)
}

func assertReferenceProvisionRanOnce(t *testing.T, controller *Runtime, directory string, operation store.OperationRecord) {
	t.Helper()
	create := assertReferenceStepStatus(t, operation, "create-instance", protocolstate.StepSucceeded)
	if create.Attempt != 1 {
		t.Fatalf("recovered create attempt = %d, want one", create.Attempt)
	}
	assertReferenceCalls(t, directory, "hosting", []string{
		"hosting.instance.create", "hosting.instance.wait", "hosting.bootstrap.deliver", "hosting.bootstrap.inspect",
	})
	scope := store.LogicalServerLockScope(referenceEnvironment, referenceServer)
	if _, err := controller.Store.GetResourceLock(scope); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("original lock after success = %v, want not found", err)
	}
}
