package workflow

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// The provider creates the VM, then the controller process dies before the
// create step's result is durable. The next process opens the same Bolt
// file from disk, not the dead process's handle, and must find the original
// VM by its resource key instead of creating another one.

// isProvisionCreateResult reports whether next records the create step's
// success, the write a crash here must lose.
func isProvisionCreateResult(next store.OperationRecord) bool {
	return operationStep(next, provisionCreateStep).Status == protocolstate.StepSucceeded
}

// lifecycleCrashingStore also dies on the combined operation and logical
// server write. Provision projects lifecycle state, so the engine records
// its step results through UpdateOperationAndLogicalServer, which the
// embedded crashingStore would otherwise let through.
type lifecycleCrashingStore struct {
	*crashingStore
}

func (s lifecycleCrashingStore) UpdateOperationAndLogicalServer(expectedOperationRevision uint64, operation store.OperationRecord, expectedServerRevision uint64, server store.LogicalServer) (store.StoredOperation, store.StoredLogicalServer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.crashed || s.point.before(operation) {
		s.crashed = true
		return store.StoredOperation{}, store.StoredLogicalServer{}, errSimulatedCrash
	}
	return s.BoltStore.UpdateOperationAndLogicalServer(expectedOperationRevision, operation, expectedServerRevision, server)
}

// provisionEngine builds a fresh controller process: a new workflow and
// engine over operations, with no in-memory state from earlier processes.
func provisionEngine(t *testing.T, f provisionPlanFixture, operations store.OperationStore, lifecycle *store.BoltStore) *Engine {
	t.Helper()
	workflow, err := NewServerProvisionWorkflow(lifecycle, lifecycle, f.registry, f.schemas, &staticProvisionProfileResolver{profile: f.profile}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	definitions := NewDefinitions()
	if err := definitions.Register("server.provision", workflow); err != nil {
		t.Fatal(err)
	}
	engine, err := NewEngine(operations, f.registry, f.schemas, definitions, &testResumeAuthorizer{}, time.Minute, 3)
	if err != nil {
		t.Fatal(err)
	}
	return engine
}

// reopenBolt closes the dead process's store and opens the same file again.
func reopenBolt(t *testing.T, f provisionPlanFixture) *store.BoltStore {
	t.Helper()
	if err := f.store.Close(); err != nil {
		t.Fatalf("close the first process's store: %v", err)
	}
	reopened, err := store.OpenBolt(f.path)
	if err != nil {
		t.Fatalf("reopen %s: %v", f.path, err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	return reopened
}

func TestFaultLostCreateResultSurvivesStoreReopen(t *testing.T) {
	f := newProvisionPlanFixture(t)
	acceptProvisionForFaults(t, f)
	created := fakeadapter.Reply{Outcome: adapter.OutcomeCompleted, Output: []byte(`{"instance_ref":` + provisionLostVM + `,"state":"creating","observed_at":"` + time.Now().UTC().Format(time.RFC3339Nano) + `"}`), ObservedAt: time.Now().UTC()}
	// A second completing create is scripted: a blind repeat would succeed
	// and make a second VM instead of failing loudly.
	scripts := map[string][]fakeadapter.Reply{
		"hosting.instance.create":               {created, created},
		"hosting.instance.find_by_resource_key": {provisionLookupReply(t, f, true, provisionLostVM)},
	}
	for capability, replies := range scripts {
		if err := f.hosting.SetScript(capability, replies...); err != nil {
			t.Fatal(err)
		}
	}

	dying := lifecycleCrashingStore{&crashingStore{BoltStore: f.store, point: crashPoint{before: isProvisionCreateResult}}}
	if _, err := provisionEngine(t, f, dying, f.store).Run(context.Background(), f.operation.OperationID); !errors.Is(err, errSimulatedCrash) {
		t.Fatalf("first process error = %v, want the simulated crash", err)
	}
	if creates := provisionCallCount(f, "hosting.instance.create"); creates != 1 {
		t.Fatalf("provider creates before the crash = %d, want 1", creates)
	}

	reopened := reopenBolt(t, f)
	f.store = reopened
	engine := provisionEngine(t, f, reopened, reopened)
	interrupted, err := reopened.GetOperation(f.operation.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if step := operationStep(interrupted.Record, provisionCreateStep); step.Status != protocolstate.StepRunning || step.Attempt != 1 {
		t.Fatalf("create step on disk after the crash = %s attempt %d (error %s), want running attempt 1", step.Status, step.Attempt, step.Error)
	}
	recovered, err := engine.Recover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(recovered) != 1 || recovered[0].Record.OperationID != f.operation.OperationID {
		t.Fatalf("recovered %d operations, want only %s", len(recovered), f.operation.OperationID)
	}
	want := provisionFaultState{Operation: protocolstate.OperationReconciling, Step: protocolstate.StepOutcomeUnknown,
		ErrorCode: "core.adapter.outcome_unknown", Creates: 1, Capacity: store.CapacityCreateOutcomeUnknown}
	if got := provisionFaultSnapshot(t, f, recovered[0]); got != want {
		t.Fatalf("after recovery:\n  got  %+v\n  want %+v", got, want)
	}

	reconciled, err := engine.Advance(context.Background(), f.operation.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	want = provisionFaultState{Operation: protocolstate.OperationRunning, Step: protocolstate.StepSucceeded, Creates: 1, Lookups: 1,
		Capacity: store.CapacityCreateOutcomeUnknown, InstanceRef: provisionLostVM}
	if got := provisionFaultSnapshot(t, f, reconciled); got != want {
		t.Fatalf("after reconciliation:\n  got  %+v\n  want %+v", got, want)
	}
}
