package workflow

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// These tests interrupt the completion check of the real server workflows,
// each on a real bbolt store and with every adapter step already succeeded.

// completionRun is one such operation. A workflow's set functions replace its
// evidence sources and return how to restore them.
type completionRun struct {
	store      *store.BoltStore
	engine     *Engine
	id         string
	calls      func() int
	setServers func(store.LifecycleOperationStore) func()
	setBackups func(ServerDestroyBackupResolver) func()
	// provision and broker are set only for a provision and a backup.
	provision *ServerProvisionWorkflow
	broker    *FileServerBackupTransferBroker
}

// completionSwap sets field to value and returns how to restore it.
func completionSwap[T any](field *T, value T) func() {
	original := *field
	*field = value
	return func() { *field = original }
}

func completionSwapper[T any](field *T) func(T) func() {
	return func(value T) func() { return completionSwap(field, value) }
}

func completionCalls(fakes ...*fakeadapter.Scripted) func() int {
	return func() int {
		total := 0
		for _, fake := range fakes {
			total += len(fake.Calls())
		}
		return total
	}
}

func newCompletionStart(t *testing.T) completionRun {
	f := newServerStartFixture(t, true, adapter.OutcomeCompleted, "active")
	return completionRun{store: f.store, engine: f.engine, id: f.operation.Record.OperationID,
		calls: completionCalls(f.hosting, f.execution, f.game), setServers: completionSwapper(&f.workflow.servers)}
}

func newCompletionStop(t *testing.T) completionRun {
	f := newServerStopFixture(t, adapter.OutcomeCompleted, adapter.OutcomeCompleted)
	return completionRun{store: f.base.store, engine: f.engine, id: f.operation.Record.OperationID,
		calls: completionCalls(f.base.hosting, f.base.execution, f.base.game), setServers: completionSwapper(&f.workflow.servers)}
}

func newCompletionDestroy(t *testing.T) completionRun {
	f := newServerDestroyFixture(t)
	scriptDestroyFault(t, f, completedDestroyReply(), destroyInspection{state: "active"}, destroyInspection{state: "destroyed"})
	return completionRun{store: f.base.store, engine: f.engine, id: f.operation.Record.OperationID,
		calls: completionCalls(f.base.hosting, f.base.execution, f.base.game), setBackups: completionSwapper(&f.workflow.backups)}
}

func newCompletionRecover(t *testing.T) completionRun {
	f := newRecoverFixture(t)
	accepted := f.accept(t)
	return completionRun{store: f.store, engine: f.engine(t, f.store, f.workflow), id: accepted.Record.OperationID,
		calls: func() int { return len(f.log.snapshot()) }, setServers: completionSwapper(&f.workflow.servers)}
}

func newCompletionBackup(t *testing.T) completionRun {
	f := newBackupEngineEvidence(t, context.Background(), false)
	return completionRun{store: f.durable, engine: f.engine, id: f.backupID,
		calls: func() int { return len(f.calls) }, broker: f.definition.transfers.(*FileServerBackupTransferBroker)}
}

// newCompletionProvision scripts each planned call with the output that the
// completed provision fixture records for its step. The outputs are built after
// the capacity slot is reserved, because an earlier observation is refused.
func newCompletionProvision(t *testing.T) completionRun {
	t.Helper()
	f := newProvisionPlanFixture(t)
	engine := acceptProvisionForFaults(t, f)
	completed := provisionR3Complete(t, false)
	fakes := map[string]*fakeadapter.Scripted{"hosting.fake": f.hosting, "execution.fake": f.execution, "game.paper": f.game}
	for _, step := range completed.operation.Steps {
		reply := fakeadapter.Reply{Outcome: adapter.OutcomeCompleted, Output: step.Output, ObservedAt: time.Now().UTC()}
		if err := fakes[step.AdapterID].SetScript(step.CapabilityName, reply); err != nil {
			t.Fatal(err)
		}
	}
	return completionRun{store: f.store, engine: engine, id: f.operation.OperationID,
		calls: completionCalls(f.hosting, f.execution, f.game), provision: f.workflow}
}

// finishSteps advances until every step succeeded, leaving only completion.
func (r completionRun) finishSteps(t *testing.T) {
	t.Helper()
	for range 16 {
		stored, err := r.engine.Advance(context.Background(), r.id)
		if err != nil {
			t.Fatal(err)
		}
		if allStepsComplete(stored.Record) {
			return
		}
	}
	t.Fatal("the operation's steps did not complete")
}

// completionSnapshot is everything a completion attempt could change.
type completionSnapshot struct {
	Operation store.StoredOperation
	Server    store.StoredLogicalServer
	Capacity  []store.CapacityReservation
	Calls     int
}

func (r completionRun) snapshot(t *testing.T) completionSnapshot {
	t.Helper()
	operation, err := r.store.GetOperation(r.id)
	if err != nil {
		t.Fatal(err)
	}
	server, err := r.store.GetLogicalServer(operation.Record.Target.EnvironmentID, operation.Record.Target.ServerID)
	if err != nil {
		t.Fatal(err)
	}
	capacity, err := r.store.ListCapacityReservations()
	if err != nil {
		t.Fatal(err)
	}
	return completionSnapshot{Operation: operation, Server: server, Capacity: capacity, Calls: r.calls()}
}

// completionServers lets a test act on, or fail, a workflow's own
// logical-server reads. The engine keeps using the real store.
type completionServers struct {
	store.LifecycleOperationStore
	onRead func() error
}

func (s *completionServers) GetLogicalServer(environmentID, serverID string) (store.StoredLogicalServer, error) {
	if err := s.onRead(); err != nil {
		return store.StoredLogicalServer{}, err
	}
	return s.LifecycleOperationStore.GetLogicalServer(environmentID, serverID)
}

// completionSchemas ends the run at the first engine check after the
// operation was loaded, which is before the completion check starts.
type completionSchemas struct {
	schemaRuntime
	stop context.CancelFunc
}

func (s completionSchemas) ProtocolVersion() string {
	s.stop()
	return s.schemaRuntime.ProtocolVersion()
}

// completionBackups fails the destroy workflow's backup lookups.
type completionBackups struct{ lookup func() error }

func (b completionBackups) ResolveVerifiedServerBackup(context.Context, store.LogicalServer, string, string) (VerifiedServerBackup, error) {
	return VerifiedServerBackup{}, b.lookup()
}

// completionCapacity fails the capacity call named by failing.
type completionCapacity struct {
	ProvisionCapacityStore
	failing string
}

func (c completionCapacity) fail(call string) error {
	if call != c.failing {
		return nil
	}
	return completionDamagedRecord()
}

func (c completionCapacity) GetCapacityReservation(id string) (store.CapacityReservation, error) {
	if err := c.fail("load"); err != nil {
		return store.CapacityReservation{}, err
	}
	return c.ProvisionCapacityStore.GetCapacityReservation(id)
}

func (c completionCapacity) ObserveCapacity(id string, observation store.CapacityProviderObservation) (store.CapacityReservation, error) {
	if err := c.fail("observe"); err != nil {
		return store.CapacityReservation{}, err
	}
	return c.ProvisionCapacityStore.ObserveCapacity(id, observation)
}

func (c completionCapacity) RecordCapacityReady(serverID, environmentID, instanceID string, readyAt time.Time) (store.CapacityReservation, error) {
	if err := c.fail("ready"); err != nil {
		return store.CapacityReservation{}, err
	}
	return c.ProvisionCapacityStore.RecordCapacityReady(serverID, environmentID, instanceID, readyAt)
}

// completionDamagedRecord is the store's error for a record it cannot decode.
func completionDamagedRecord() error {
	return fmt.Errorf("%w: decode record: %s", store.ErrCorruptStore, completionRawText)
}

// Each fault prevents one completion check and returns how to lift it.
type completionFault func(r completionRun, stop context.CancelFunc) func()

func faultStopBeforeCheck(r completionRun, stop context.CancelFunc) func() {
	return completionSwap[schemaRuntime](&r.engine.schemas, completionSchemas{r.engine.schemas, stop})
}

func faultStopDuringServerRead(r completionRun, stop context.CancelFunc) func() {
	return r.setServers(&completionServers{r.store, func() error { stop(); return nil }})
}

func faultWorkflowServerRead(r completionRun, _ context.CancelFunc) func() {
	return r.setServers(&completionServers{r.store, completionDamagedRecord})
}

func faultStopDuringBackupLookup(r completionRun, stop context.CancelFunc) func() {
	return r.setBackups(completionBackups{func() error { stop(); return context.Canceled }})
}

func faultDamagedBackupRecord(r completionRun, _ context.CancelFunc) func() {
	return r.setBackups(completionBackups{completionDamagedRecord})
}

func faultCapacity(call string) completionFault {
	return func(r completionRun, _ context.CancelFunc) func() {
		return completionSwap[ProvisionCapacityStore](&r.provision.capacity, completionCapacity{r.store, call})
	}
}

// faultStagingUnreadable makes the real broker fail to list its staging
// directory. Every platform refuses a path that contains a zero byte with a
// file-access error that is neither "permission denied" nor "does not exist".
func faultStagingUnreadable(r completionRun, _ context.CancelFunc) func() {
	return completionSwap(&r.broker.root, r.broker.root+"\x00")
}

// completionCase is one interrupted completion check and the error its run
// must return.
type completionCase struct {
	name  string
	build func(*testing.T) completionRun
	fault completionFault
	want  string
}

// check interrupts one completion check, which must leave the operation, the
// server and the capacity slots exactly as they were. The next run must then
// finish without another adapter call.
func (tc completionCase) check(t *testing.T) {
	run := tc.build(t)
	run.finishSteps(t)
	before := run.snapshot(t)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()

	lift := tc.fault(run, stop)
	_, err := run.engine.Run(ctx, run.id)
	engineR5ExpectErr(t, err, tc.want)
	after := run.snapshot(t)
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("the check changed durable state or called an adapter: operation %s (%s), server %s, calls %d -> %d",
			after.Operation.Record.Status, after.Operation.Record.Error, after.Server.Record.LifecycleState, before.Calls, after.Calls)
	}

	lift()
	finished, err := run.engine.Run(context.Background(), run.id)
	engineR5ExpectErr(t, err, "")
	if finished.Record.Status != protocolstate.OperationSucceeded {
		t.Errorf("next run = %s (%s), want succeeded", finished.Record.Status, finished.Record.Error)
	}
	if calls := run.calls(); calls != before.Calls {
		t.Errorf("adapter calls = %d after the next run, want still %d", calls, before.Calls)
	}
}

const (
	completionStopped    = "context canceled"
	completionDamaged    = completionUnreadPrefix + "corrupt operation store"
	completionFileAccess = completionUnreadPrefix + "file access failed"
)

func TestServerWorkflowSurvivesAnInterruptedCompletionCheck(t *testing.T) {
	for _, tc := range []completionCase{
		{name: "start stopped before the check", build: newCompletionStart, fault: faultStopBeforeCheck, want: completionStopped},
		{name: "start stopped while building the result", build: newCompletionStart, fault: faultStopDuringServerRead, want: completionStopped},
		{name: "stop stopped before the check", build: newCompletionStop, fault: faultStopBeforeCheck, want: completionStopped},
		{name: "destroy stopped during the backup lookup", build: newCompletionDestroy, fault: faultStopDuringBackupLookup, want: completionStopped},
		{name: "destroy with a damaged backup record", build: newCompletionDestroy, fault: faultDamagedBackupRecord, want: completionDamaged},
		{name: "provision with a damaged capacity record", build: newCompletionProvision, fault: faultCapacity("load"), want: completionDamaged},
		{name: "provision that cannot record its readiness", build: newCompletionProvision, fault: faultCapacity("ready"), want: completionDamaged},
		{name: "backup with unreadable staging", build: newCompletionBackup, fault: faultStagingUnreadable, want: completionFileAccess},
	} {
		t.Run(tc.name, tc.check)
	}
}

// TestWorkflowServerReadErrorReachesTheEngine pins that start, stop and recover
// return the cause of a failed logical-server read, so the engine recognises
// it. It does not reproduce a false failure in production: there the engine reads
// the same store, and it cannot record a failure while that server record is
// damaged. Only the workflow's own read fails here.
func TestWorkflowServerReadErrorReachesTheEngine(t *testing.T) {
	for _, tc := range []completionCase{
		{name: "start", build: newCompletionStart, fault: faultWorkflowServerRead, want: completionDamaged},
		{name: "stop", build: newCompletionStop, fault: faultWorkflowServerRead, want: completionDamaged},
		{name: "recover", build: newCompletionRecover, fault: faultWorkflowServerRead, want: completionDamaged},
	} {
		t.Run(tc.name, tc.check)
	}
}

// TestProvisionCompletionKeepsTheCauseOfAFailedObservation covers the one
// capacity call that the engine test above cannot reach: every provision step
// after the create already observes the instance, so completion observes it
// only if none did.
func TestProvisionCompletionKeepsTheCauseOfAFailedObservation(t *testing.T) {
	completed := provisionR3Complete(t, false)
	completed.f.workflow.capacity = completionCapacity{completed.f.store, "observe"}
	err := completed.f.workflow.ValidateCompletion(context.Background(), completed.operation)
	engineR5ExpectErr(t, err, "record exact provisioned capacity: corrupt operation store: decode record: "+completionRawText)
	if !errors.Is(err, store.ErrCorruptStore) {
		t.Error("the error does not carry store.ErrCorruptStore")
	}
}
