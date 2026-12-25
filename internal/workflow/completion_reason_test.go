package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// completionScript scripts both completion stages of a test definition. A
// stage may end the run first, as a controller stop does.
type completionScript struct {
	*testDefinition
	validate    func() error
	buildResult func() (json.RawMessage, error)
	validations int
	builds      int
}

func (d *completionScript) ValidateCompletion(context.Context, store.OperationRecord) error {
	d.validations++
	if d.validate == nil {
		return nil
	}
	return d.validate()
}

func (d *completionScript) BuildSuccessResult(ctx context.Context, operation store.OperationRecord) (json.RawMessage, error) {
	d.builds++
	if d.buildResult == nil {
		return d.testDefinition.BuildSuccessResult(ctx, operation)
	}
	return d.buildResult()
}

// completionStage names the completion call that returns the scripted error.
type completionStage string

const (
	stageValidate completionStage = "postcondition check"
	stageResult   completionStage = "success result"
)

// newCompletionEnv returns an operation whose only step already succeeded,
// with a definition whose stage returns err, after ending the run when stop
// is true.
func newCompletionEnv(t *testing.T, stage completionStage, stop bool, err error) (*engineR5Env, *completionScript) {
	t.Helper()
	env := engineR5NewEnv(t, engineR5Options{seed: engineR5Seed(protocolstate.OperationRunning, "", protocolstate.StepSucceeded)})
	script := &completionScript{testDefinition: env.fixture.definition}
	answer := func() error {
		if stop {
			env.cancel()
		}
		return err
	}
	if stage == stageValidate {
		script.validate = answer
	} else {
		script.buildResult = func() (json.RawMessage, error) { return nil, answer() }
	}
	engineR5Replace(t, env, script)
	return env, script
}

func completionStages() []completionStage { return []completionStage{stageValidate, stageResult} }

const completionUnreadPrefix = "operation completion could not be checked: "

// completionRawText stands for adapter, store or path text that must not
// leave the engine.
const completionRawText = "raw detail /srv/private"

func TestCompletionCheckThatProvesNothingWritesNothing(t *testing.T) {
	denied := &fs.PathError{Op: "open", Path: completionRawText, Err: fs.ErrPermission}
	for _, tc := range []struct {
		name string
		stop bool
		err  error
		want string
	}{
		{name: "run ended and the check says so", stop: true, err: context.Canceled, want: "context canceled"},
		{name: "run ended and the check reports something else", stop: true, err: errors.New("not ready"), want: "context canceled"},
		{name: "run ended during an unreadable record", stop: true, err: store.ErrCorruptStore, want: "context canceled"},
		{name: "store record unreadable", err: fmt.Errorf("%w: decode: %s", store.ErrCorruptStore, completionRawText),
			want: completionUnreadPrefix + "corrupt operation store"},
		{name: "wrapped store error", err: fmt.Errorf("resolve %s: %w", completionRawText, store.ErrCorruptStore),
			want: completionUnreadPrefix + "corrupt operation store"},
		{name: "resolver timed out", err: fmt.Errorf("%s: %w", completionRawText, context.DeadlineExceeded),
			want: completionUnreadPrefix + "context deadline exceeded"},
		{name: "resolver cancelled itself", err: fmt.Errorf("%s: %w", completionRawText, context.Canceled),
			want: completionUnreadPrefix + "context canceled"},
		{name: "file access refused", err: fmt.Errorf("verify: %w", denied), want: completionUnreadPrefix + "file access failed"},
	} {
		for _, stage := range completionStages() {
			t.Run(tc.name+"/"+string(stage), func(t *testing.T) {
				env, _ := newCompletionEnv(t, stage, tc.stop, tc.err)
				stored, err := env.engine.Run(env.ctx, env.id)
				engineR5ExpectErr(t, err, tc.want)
				engineR5ExpectWrites(t, env)
				if stored.Record.Status != protocolstate.OperationRunning || len(stored.Record.Error) != 0 {
					t.Errorf("returned operation = %s, error %s; want it running without an error", stored.Record.Status, stored.Record.Error)
				}
			})
		}
	}
}

// TestCompletionErrorsThatStayFinal keeps today's outcome for every error
// the engine cannot attribute to unreadable evidence, including records that
// were read and are not there.
func TestCompletionErrorsThatStayFinal(t *testing.T) {
	unmet := engineR5Refused("core.workflow.postcondition_unmet", "safety_blocked", "Completed adapter steps did not satisfy the operation's required postconditions.")
	invalid := protocolError("core.workflow.result_invalid", "safety_blocked", "The workflow could not produce a schema-valid success result.", "engine-r5", false, "operator_review", true)
	missing := &fs.PathError{Op: "open", Path: "sidecar", Err: fs.ErrNotExist}
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"unmet postcondition", errors.New("not ready")},
		{"unmet postcondition quoting a read failure", errors.New("not ready: corrupt operation store")},
		{"operation not found", fmt.Errorf("resolve: %w", store.ErrNotFound)},
		{"logical server not found", store.ErrLogicalServerNotFound},
		{"capacity reservation not found", store.ErrCapacityNotFound},
		{"capacity conflict", store.ErrCapacityConflict},
		{"evidence file missing", missing},
	} {
		for _, stage := range completionStages() {
			want := engineR5ErrorCase{wantStatus: protocolstate.OperationFailed, wantStep: protocolstate.StepSucceeded, wantOp: unmet}
			if stage == stageResult {
				want.wantStatus, want.wantOp = protocolstate.OperationNeedsOperator, invalid
			}
			t.Run(tc.name+"/"+string(stage), func(t *testing.T) {
				env, _ := newCompletionEnv(t, stage, false, tc.err)
				stored, err := env.engine.Run(env.ctx, env.id)
				engineR5ExpectErr(t, err, "")
				if stored.Record.Status != want.wantStatus || len(env.store.engineR5Writes()) != 1 {
					t.Errorf("operation = %s after %d writes, want %s after 1", stored.Record.Status, len(env.store.engineR5Writes()), want.wantStatus)
				}
				engineR5ExpectError(t, "operation error", stored.Record.Error, want.wantOp)
			})
		}
	}
}

// TestCompletionThatFinishedIsRecordedDespiteAStop keeps an answer that the
// definition did give: a stop only discards a check that failed.
func TestCompletionThatFinishedIsRecordedDespiteAStop(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result json.RawMessage
		want   protocolstate.OperationStatus
	}{
		{"valid result", genericResult(testOperationType), protocolstate.OperationSucceeded},
		{"invalid result", json.RawMessage(`{}`), protocolstate.OperationNeedsOperator},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, script := newCompletionEnv(t, stageValidate, true, nil)
			script.buildResult = func() (json.RawMessage, error) { return tc.result, nil }
			stored, err := env.engine.Run(env.ctx, env.id)
			engineR5ExpectErr(t, err, "")
			if stored.Record.Status != tc.want {
				t.Errorf("status = %s, want %s", stored.Record.Status, tc.want)
			}
		})
	}
}

// TestUnreadableCompletionIsCheckedOncePerRun shows that an unreadable
// source neither spins inside a run nor holds the operation once it can be
// read again, and that a postcondition then found unmet still fails.
func TestUnreadableCompletionIsCheckedOncePerRun(t *testing.T) {
	for _, tc := range []struct {
		name  string
		final error
		want  protocolstate.OperationStatus
	}{
		{"then satisfied", nil, protocolstate.OperationSucceeded},
		{"then unmet", errors.New("not ready"), protocolstate.OperationFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, script := newCompletionEnv(t, stageValidate, false, store.ErrCorruptStore)
			for run := 1; run <= 3; run++ {
				_, err := env.engine.Run(env.ctx, env.id)
				engineR5ExpectErr(t, err, completionUnreadPrefix+"corrupt operation store")
				if script.validations != run || script.builds != 0 {
					t.Fatalf("after run %d: %d checks and %d results, want %d and 0", run, script.validations, script.builds, run)
				}
			}
			engineR5ExpectWrites(t, env)
			script.validate = func() error { return tc.final }
			stored, err := env.engine.Run(env.ctx, env.id)
			engineR5ExpectErr(t, err, "")
			if stored.Record.Status != tc.want {
				t.Errorf("status = %s, want %s", stored.Record.Status, tc.want)
			}
		})
	}
}

// completionServers lets a test act on, or fail, a workflow's own
// logical-server reads. The engine keeps using the real store.
type completionServers struct {
	store.LifecycleOperationStore
	onRead func() error
}

func (s *completionServers) GetLogicalServer(environmentID, serverID string) (store.StoredLogicalServer, error) {
	if s.onRead != nil {
		if err := s.onRead(); err != nil {
			return store.StoredLogicalServer{}, err
		}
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

// completionRun is a real server workflow on a real store, advanced until
// every adapter step has succeeded.
type completionRun struct {
	base   serverStartFixture
	engine *Engine
	id     string
	// setServers and setBackups replace the workflow's evidence sources and
	// return a function that restores them.
	setServers func(store.LifecycleOperationStore) func()
	setBackups func(ServerDestroyBackupResolver) func()
}

// completionSwap sets field to value and returns how to restore it.
func completionSwap[T any](field *T, value T) func() {
	original := *field
	*field = value
	return func() { *field = original }
}

func newCompletionStart(t *testing.T) completionRun {
	fixture := newServerStartFixture(t, true, adapter.OutcomeCompleted, "active")
	return completionRun{base: fixture, engine: fixture.engine, id: fixture.operation.Record.OperationID,
		setServers: func(servers store.LifecycleOperationStore) func() {
			return completionSwap(&fixture.workflow.servers, servers)
		}}
}

func newCompletionStop(t *testing.T) completionRun {
	fixture := newServerStopFixture(t, adapter.OutcomeCompleted, adapter.OutcomeCompleted)
	return completionRun{base: fixture.base, engine: fixture.engine, id: fixture.operation.Record.OperationID,
		setServers: func(servers store.LifecycleOperationStore) func() {
			return completionSwap(&fixture.workflow.servers, servers)
		}}
}

func newCompletionDestroy(t *testing.T) completionRun {
	fixture := newServerDestroyFixture(t)
	scriptDestroyFault(t, fixture, completedDestroyReply(), destroyInspection{state: "active"}, destroyInspection{state: "destroyed"})
	return completionRun{base: fixture.base, engine: fixture.engine, id: fixture.operation.Record.OperationID,
		setBackups: func(backups ServerDestroyBackupResolver) func() {
			return completionSwap(&fixture.workflow.backups, backups)
		}}
}

// finishSteps advances until every step succeeded, leaving only completion.
func (r completionRun) finishSteps(t *testing.T) {
	t.Helper()
	for range 12 {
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
	Calls     int
}

func (r completionRun) snapshot(t *testing.T) completionSnapshot {
	t.Helper()
	operation, err := r.base.store.GetOperation(r.id)
	if err != nil {
		t.Fatal(err)
	}
	server, err := r.base.store.GetLogicalServer(startTestEnvID, startTestServerID)
	if err != nil {
		t.Fatal(err)
	}
	calls := len(r.base.hosting.Calls()) + len(r.base.execution.Calls()) + len(r.base.game.Calls())
	return completionSnapshot{Operation: operation, Server: server, Calls: calls}
}

// Each fault prevents one completion check and returns how to lift it.
type completionFault func(r completionRun, stop context.CancelFunc) func()

func faultStopBeforeCheck(r completionRun, stop context.CancelFunc) func() {
	return completionSwap[schemaRuntime](&r.engine.schemas, completionSchemas{r.engine.schemas, stop})
}

func faultStopDuringServerRead(r completionRun, stop context.CancelFunc) func() {
	return r.setServers(&completionServers{r.base.store, func() error { stop(); return nil }})
}

func faultUnreadableServer(r completionRun, _ context.CancelFunc) func() {
	return r.setServers(&completionServers{r.base.store, func() error {
		return fmt.Errorf("%w: decode logical server: %s", store.ErrCorruptStore, completionRawText)
	}})
}

func faultStopDuringBackupLookup(r completionRun, stop context.CancelFunc) func() {
	return r.setBackups(completionBackups{func() error { stop(); return context.Canceled }})
}

func faultUnreadableBackup(r completionRun, _ context.CancelFunc) func() {
	return r.setBackups(completionBackups{func() error { return fmt.Errorf("%w: decode operation: %s", store.ErrCorruptStore, completionRawText) }})
}

// TestServerWorkflowSurvivesAnInterruptedCompletionCheck drives the real
// workflows. Every adapter step has succeeded, so an interrupted or
// unreadable check must leave the operation and the server exactly as they
// were, and the next run must finish without another adapter call.
func TestServerWorkflowSurvivesAnInterruptedCompletionCheck(t *testing.T) {
	const stopped, unreadable = "context canceled", completionUnreadPrefix + "corrupt operation store"
	for _, tc := range []struct {
		name  string
		build func(*testing.T) completionRun
		fault completionFault
		want  string
	}{
		{"start stopped before the check", newCompletionStart, faultStopBeforeCheck, stopped},
		{"start stopped while building the result", newCompletionStart, faultStopDuringServerRead, stopped},
		{"start with an unreadable server record", newCompletionStart, faultUnreadableServer, unreadable},
		{"stop stopped before the check", newCompletionStop, faultStopBeforeCheck, stopped},
		{"stop with an unreadable server record", newCompletionStop, faultUnreadableServer, unreadable},
		{"destroy stopped during the backup lookup", newCompletionDestroy, faultStopDuringBackupLookup, stopped},
		{"destroy with an unreadable backup record", newCompletionDestroy, faultUnreadableBackup, unreadable},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			if calls := run.snapshot(t).Calls; calls != before.Calls {
				t.Errorf("adapter calls = %d after the next run, want still %d", calls, before.Calls)
			}
		})
	}
}
