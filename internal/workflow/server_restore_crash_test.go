package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// These tests stop the controller in the middle of one restore step and start
// it again on the same files, with a new store, engine and staging broker.

const (
	interruptedRestoreID = "restore-e2e"
	generationBefore     = "generation-before"
	generationRestored   = "restore-" + interruptedRestoreID
)

// restoreWorld answers every restore call from what the restore has done so
// far. It outlives the controller, so it answers a repeated call too.
type restoreWorld struct {
	adapterRuntime
	fixture *restorePlanTestFixture
	storage *stagedRestoreStorage
	unit    string
	// disk is the world on the server and memory the one that its running process
	// holds. A process loads the disk when it starts and saves it when it stops.
	disk, memory string
	// accepts makes the restore write answer that it only began. Its outcome is
	// then found by inspecting it.
	accepts bool
	// after, when set, is told each step whose call was answered.
	after func(stepID string)
	// oldInspection dates every restore inspection as early as a first attempt
	// allows: a clock skew before that attempt was dispatched.
	oldInspection bool
	calls         []string
}

func (w *restoreWorld) Invoke(ctx context.Context, adapterID string, request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	name := request.Params.Capability
	fakes := map[string]*fakeadapter.Scripted{"hosting.fake": w.fixture.hosting, "execution.fake": w.fixture.execution,
		"game.paper": w.fixture.gameScript, "storage.fake": w.storage.Scripted}
	now := time.Now().UTC()
	observed := now
	if name == "game.restore.inspect" && w.oldInspection {
		operation, err := w.fixture.operationStore.GetOperation(request.Params.RequestContext.OperationID)
		if err != nil {
			return adapter.InvokeResponse{}, err
		}
		observed = operationStep(operation.Record, restoreInspectStep).StartedAt.Add(-readinessClockSkew)
	}
	output, err := json.Marshal(w.reply(name, decodeObject(request.Params.Input), observed.Format(time.RFC3339Nano)))
	if err != nil {
		return adapter.InvokeResponse{}, err
	}
	if err := fakes[adapterID].SetScript(name, w.answer(name, output, now)); err != nil {
		return adapter.InvokeResponse{}, err
	}
	response, err := w.adapterRuntime.Invoke(ctx, adapterID, request)
	if err != nil {
		return response, err
	}
	w.calls = append(w.calls, name)
	w.act(name)
	if w.after != nil {
		w.after(request.Params.RequestContext.StepID)
	}
	return response, nil
}

func (w *restoreWorld) answer(name string, output json.RawMessage, now time.Time) fakeadapter.Reply {
	if name == "game.restore" && w.accepts {
		return fakeadapter.Reply{Outcome: adapter.OutcomeAccepted, Output: output, ObservedAt: now, ExternalOperationRef: json.RawMessage(restoreR3Execution)}
	}
	return fakeadapter.Reply{Outcome: adapter.OutcomeCompleted, Output: output, ObservedAt: now}
}

// act does what an answered call does to the server.
func (w *restoreWorld) act(name string) {
	switch name {
	case "execution.unit.start":
		w.startUnit()
	case "game.restore":
		w.disk = restoredWorld
	}
}

const (
	oldWorld      = "old world"
	restoredWorld = "restored world"
)

func (w *restoreWorld) startUnit() {
	if w.unit != "running" {
		w.unit, w.memory = "running", w.disk
	}
}

func (w *restoreWorld) stopUnit() { w.unit, w.disk = "stopped", w.memory }

func (w *restoreWorld) reply(capability string, input map[string]any, now string) map[string]any {
	switch capability {
	case "hosting.instance.inspect":
		return map[string]any{"instance_ref": input["instance_ref"], "state": "active", "observed_at": now}
	case "game.compatibility.check":
		return decodeObject(w.fixture.compatibilityOutput)
	case "storage.object.get":
		return map[string]any{"object_ref": input["object_ref"], "bytes_sent": len(w.storage.data), "transfer_state": "complete",
			"computed_checksum": input["expected_checksum"], "observed_at": now}
	case "execution.unit.inspect":
		return map[string]any{"unit_ref": input["unit_ref"], "state": w.unit, "observed_at": now}
	case "execution.unit.start":
		return map[string]any{"unit_ref": input["unit_ref"], "outcome": "completed", "state": "running", "observed_at": now}
	case "game.readiness.check":
		return w.readiness(now)
	default: // game.restore and game.restore.inspect
		return map[string]any{"backup_id": "backup-1", "environment_id": startTestEnvID, "source_data_generation_id": "generation-source",
			"target": input["target"], "target_data_generation_id": input["target_data_generation_id"], "outcome": "restored", "observed_at": now,
			"restore_execution_ref": json.RawMessage(`{"adapter_id":"game.paper","environment_id":"staging","resource_kind":"restore-execution","external_id":"restore-1"}`),
			"validation_checks":     []any{map[string]any{"check_id": "world.loaded", "result": "pass", "observed_at": now}}}
	}
}

func (w *restoreWorld) readiness(now string) map[string]any {
	checks := []any{}
	for _, check := range w.fixture.profile.RequiredReadinessChecks {
		checks = append(checks, map[string]any{"check_id": check.CheckID, "check_version": check.CheckVersion, "result": "pass", "observed_at": now})
	}
	return map[string]any{"server_id": startTestServerID, "environment_id": startTestEnvID, "instance_ref": json.RawMessage(startTestInstance),
		"game_release_id": w.fixture.profile.GameReleaseID, "observed_at": now, "check_results": checks}
}

// interruptedRestore is an accepted restore over the known data of a stopped
// server. acceptAgain moves it to a later restore of the same server.
type interruptedRestore struct {
	*restorePlanTestFixture
	id      string
	engine  *Engine
	world   *restoreWorld
	replies *startedRuntimeReplies
}

func newInterruptedRestore(t *testing.T, start bool) *interruptedRestore {
	t.Helper()
	return newInterruptedRestoreWithout(t, start)
}

// newInterruptedRestoreWithout is a restore whose stored plan lacks some steps,
// as one from before those steps existed does.
func newInterruptedRestoreWithout(t *testing.T, start bool, missing ...string) *interruptedRestore {
	t.Helper()
	f := &interruptedRestore{restorePlanTestFixture: newRestorePlanTestFixture(t), id: interruptedRestoreID}
	f.missingSteps = missing
	operation, plan := f.defaultPlan(t)
	f.verifyBackupStream(t, operation, plan)
	seedKnownGeneration(t, f.operationStore, f.version, generationBefore)
	f.world = &restoreWorld{adapterRuntime: f.registry, fixture: f.restorePlanTestFixture, storage: registerStagedRestoreStorage(t, f.restorePlanTestFixture), unit: "stopped", disk: oldWorld}
	configured, err := f.workflow.WithStagedReadbacks(brokerR3New(t, 1))
	if err != nil {
		t.Fatal(err)
	}
	configured.backups = stagedRestoreBackupResolver{configured.backups}
	f.workflow = configured
	_, f.engine = f.acceptRestore(t, fmt.Sprintf(`{"backup_id":"backup-1","replace_existing_data":true,"approval_id":"approval-1","start_after_restore":%t}`, start))
	f.engine.adapters = f.world
	f.replies = newStartingRun(f.operationStore, f.engine, interruptedRestoreID).replies
	return f
}

func (f *interruptedRestore) record(t *testing.T) store.OperationRecord {
	t.Helper()
	current, err := f.operationStore.GetOperation(f.id)
	if err != nil {
		t.Fatal(err)
	}
	return current.Record
}

// crash runs the restore until the controller dies in step, before the adapter
// acts or, when acted is set, after it.
func (f *interruptedRestore) crash(t *testing.T, step string, acted bool) {
	t.Helper()
	f.replies.crashAt, f.replies.acted = step, acted
	run := startingRun{store: f.operationStore, engine: f.engine, id: f.id, replies: f.replies}
	if !run.crashes(t) {
		t.Fatalf("the restore finished without reaching %s", step)
	}
}

// restart opens the same database and staging directory in a new controller.
func (f *interruptedRestore) restart(t *testing.T) {
	t.Helper()
	readback := operationStep(f.record(t), restoreReadbackStepID(0))
	restartRestoreStaging(t, f.restorePlanTestFixture, f.workflow.readbacks, readback, false)
	f.engine = stagedRestoreEngine(t, f.restorePlanTestFixture)
	f.replies.operations = f.operationStore
	// Reconciliation inspects through the workflow, not through the engine. Its
	// calls carry the ID of the step they settle and are not a crash of it.
	f.engine.adapters, f.workflow.adapters = f.replies, f.world
	if _, err := f.engine.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func (f *interruptedRestore) run(t *testing.T) store.OperationRecord {
	t.Helper()
	finished, err := f.engine.Run(t.Context(), f.id)
	if err != nil {
		t.Fatal(err)
	}
	return finished.Record
}

// state is what the store holds about the restore, one of its steps, and the
// server.
func (f *interruptedRestore) state(t *testing.T, stepID string) stoppedState {
	t.Helper()
	operation, server := f.record(t), restoreTestLogicalServer(t, f.restorePlanTestFixture)
	step := operationStep(operation, stepID)
	lock, err := f.operationStore.GetResourceLock(store.LogicalServerLockScope(startTestEnvID, startTestServerID))
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	return stoppedState{operation.Status, step.Status, step.Attempt, server.LifecycleState, server.DataGenerationStatus, lock.OperationID}
}

func (f *interruptedRestore) check(t *testing.T, stepID string, want stoppedState) {
	t.Helper()
	if got := f.state(t, stepID); got != want {
		t.Fatalf("restore after an interruption in %s:\n got %+v\nwant %+v\nerror %s", stepID, got, want, f.record(t).Error)
	}
}

// sent counts the calls of a capability that its adapter answered.
func (f *interruptedRestore) sent(capability string) int {
	count := 0
	for _, call := range f.world.calls {
		if call == capability {
			count++
		}
	}
	return count
}

// checkRestored requires a finished restore in which only the interrupted step
// ran twice, on one restore write and, when it was asked for, one unit start.
func (f *interruptedRestore) checkRestored(t *testing.T, plan restoreReadPlan, stepID string) {
	t.Helper()
	f.check(t, stepID, stoppedState{protocolstate.OperationSucceeded, protocolstate.StepSucceeded, 2, plan.server, "known", ""})
	finished := f.record(t)
	for _, step := range finished.Steps {
		if step.StepID != stepID && step.Attempt != 1 {
			t.Errorf("%s ran %d times; only %s was interrupted", step.StepID, step.Attempt, stepID)
		}
	}
	if server := restoreTestLogicalServer(t, f.restorePlanTestFixture); server.DataGenerationID != generationRestored {
		t.Errorf("data generation = %s, want %s", server.DataGenerationID, generationRestored)
	}
	starts := 0
	if plan.start {
		starts = 1
		f.checkProvenRuntime(t, finished)
	}
	f.checkSent(t, 1, starts)
}

func (f *interruptedRestore) checkSent(t *testing.T, writes, starts int) {
	t.Helper()
	if got, want := [2]int{f.sent("game.restore"), f.sent("execution.unit.start")}, [2]int{writes, starts}; got != want {
		t.Errorf("restore writes and unit starts = %v, want %v", got, want)
	}
}

// checkProvenRuntime requires the recorded inspection and readiness evidence to
// name the runtime that is running now.
func (f *interruptedRestore) checkProvenRuntime(t *testing.T, finished store.OperationRecord) {
	t.Helper()
	running := f.replies.runtime(f.replies.starts)
	for _, step := range []string{restoreVerifyRuntimeStep, restoreReadinessStep} {
		if named := stepFieldString(operationStep(finished, step).Output, "runtime_id"); named != running {
			t.Errorf("%s names runtime %q, want %q", step, named, running)
		}
	}
}

// TestRestoreInspectionIsBoundByItsOwnAttempt pins the oldest observation that
// proves a restore. A first attempt is bounded by its start and a repeated one
// by its recorded reply, both less the clock-skew allowance.
func TestRestoreInspectionIsBoundByItsOwnAttempt(t *testing.T) {
	recorded := time.Now().UTC()
	started := recorded.Add(-10 * time.Minute)
	for _, tc := range []struct {
		name     string
		attempt  int
		recorded *time.Time
		observed time.Time
		want     bool
	}{
		{"first attempt, oldest accepted", 1, &recorded, started.Add(-readinessClockSkew), true},
		{"first attempt, too old", 1, &recorded, started.Add(-readinessClockSkew - time.Nanosecond), false},
		{"first attempt without a recorded reply", 1, nil, started, true},
		{"repeated attempt, oldest accepted", 2, &recorded, recorded.Add(-readinessClockSkew), true},
		{"repeated attempt, too old", 2, &recorded, recorded.Add(-readinessClockSkew - time.Nanosecond), false},
		{"repeated attempt, as old as the first", 2, &recorded, started, false},
		{"repeated attempt without a recorded reply", 2, nil, recorded, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPlannedRestoreR3Fixture(t, restoreR3ReplaceStart)
			restoreR3CompleteThrough(t, f, restoreStartStep)
			observed := tc.observed.Format(time.RFC3339Nano)
			restoreR3Output(restoreInspectStep, observed, "observed_at")(t, f)
			restoreR3Output(restoreInspectStep, []any{map[string]any{"check_id": "world.loaded", "result": "pass", "observed_at": observed}}, "validation_checks")(t, f)
			step := f.step(restoreInspectStep)
			step.Attempt, step.StartedAt, step.CompletedAt = tc.attempt, &started, tc.recorded
			want := "runtime start requires an explicitly requested and verified restore"
			if tc.want {
				want = ""
			}
			if got := restoreR3ErrText(restoreR3Check(f, restoreStartStep)); got != want {
				t.Errorf("start after the inspection = %q, want %q", got, want)
			}
		})
	}
}

// TestRepeatedRestoreInspectionNeedsItsOwnEvidence pins what a repeated
// inspection that is too old leaves behind: no unit start, and a server whose
// data is unknown. A first inspection of that age still passes.
func TestRepeatedRestoreInspectionNeedsItsOwnEvidence(t *testing.T) {
	refused := map[bool]stoppedState{
		true:  {protocolstate.OperationNeedsOperator, protocolstate.StepSucceeded, 2, protocolstate.ServerRestoring, "unknown", interruptedRestoreID},
		false: {protocolstate.OperationFailed, protocolstate.StepSucceeded, 2, protocolstate.ServerFailed, "unknown", ""},
	}
	for _, plan := range restoreReadPlans {
		t.Run(plan.name, func(t *testing.T) {
			first := newInterruptedRestore(t, plan.start)
			first.world.oldInspection = true
			first.run(t)
			first.check(t, restoreInspectStep, stoppedState{protocolstate.OperationSucceeded, protocolstate.StepSucceeded, 1, plan.server, "known", ""})

			repeated := newInterruptedRestore(t, plan.start)
			repeated.world.oldInspection = true
			repeated.crash(t, restoreInspectStep, true)
			repeated.restart(t)
			repeated.run(t)
			repeated.check(t, restoreInspectStep, refused[plan.start])
			repeated.checkSent(t, 1, 0)
		})
	}
}

// restoreReadCase is a read, the server in which it runs, and the server that a
// failure of the read leaves behind.
type restoreReadCase struct {
	step         string
	during, down protocolstate.ServerState
	status       string // of the data, during the read and after its failure
	generation   string // after its failure
}

// left is the state after an interruption of the read: it is still running, and
// the restore still has the server.
func (r restoreReadCase) left(attempt int) stoppedState {
	return stoppedState{protocolstate.OperationRunning, protocolstate.StepRunning, attempt, r.during, r.status, interruptedRestoreID}
}

// failed is the state after the read failed, which releases the server.
func (r restoreReadCase) failed(attempt int) stoppedState {
	return stoppedState{protocolstate.OperationFailed, protocolstate.StepFailed, attempt, r.down, r.status, ""}
}

// restoreReadsOfEveryPlan are the reads before the runtime could start. The
// data is unknown from the write until the restore is proven.
var restoreReadsOfEveryPlan = []restoreReadCase{
	{restoreInspectInstanceStep, protocolstate.ServerStopped, protocolstate.ServerStopped, "known", generationBefore},
	{restoreCompatibilityStep, protocolstate.ServerStopped, protocolstate.ServerStopped, "known", generationBefore},
	{restoreReadbackStepID(0), protocolstate.ServerStopped, protocolstate.ServerStopped, "known", generationBefore},
	{restoreInspectRuntimeStep, protocolstate.ServerStopped, protocolstate.ServerStopped, "known", generationBefore},
	{restoreInspectStep, protocolstate.ServerRestoring, protocolstate.ServerFailed, "unknown", ""},
}

type restoreReadPlan struct {
	name   string
	start  bool
	reads  []restoreReadCase
	server protocolstate.ServerState
}

var restoreReadPlans = []restoreReadPlan{
	{"starting", true, append(slices.Clone(restoreReadsOfEveryPlan),
		restoreReadCase{restoreVerifyStoppedStep, protocolstate.ServerRestoring, protocolstate.ServerFailed, "unknown", ""},
		restoreReadCase{restoreVerifyRuntimeStep, protocolstate.ServerStarting, protocolstate.ServerFailed, "unknown", generationRestored},
		restoreReadCase{restoreReadinessStep, protocolstate.ServerValidating, protocolstate.ServerFailed, "unknown", generationRestored}), protocolstate.ServerReady},
	{"stopped", false, restoreReadsOfEveryPlan, protocolstate.ServerStopped},
}

// eachRestoreRead runs check for every read of both restore plans.
func eachRestoreRead(t *testing.T, check func(*testing.T, restoreReadPlan, restoreReadCase)) {
	t.Helper()
	for _, plan := range restoreReadPlans {
		for _, read := range plan.reads {
			t.Run(plan.name+"/"+read.step, func(t *testing.T) {
				t.Parallel()
				check(t, plan, read)
			})
		}
	}
}

// TestRestoreContinuesAfterACrashInARead pins that a crash during a read
// neither holds the restore nor repeats anything but that read.
func TestRestoreContinuesAfterACrashInARead(t *testing.T) {
	for name, acted := range map[string]bool{"before the call": false, "after the call": true} {
		eachRestoreRead(t, func(t *testing.T, plan restoreReadPlan, read restoreReadCase) {
			t.Run(name, func(t *testing.T) {
				f := newInterruptedRestore(t, plan.start)
				f.crash(t, read.step, acted)
				f.check(t, read.step, read.left(1))
				f.restart(t)
				f.run(t)
				f.checkRestored(t, plan, read.step)
			})
		})
	}
}

// TestRestoreOfAFailedServerContinuesAfterACrash pins that a repeated read also
// accepts a server that was failed, here by an earlier restore, before the
// write.
func TestRestoreOfAFailedServerContinuesAfterACrash(t *testing.T) {
	for _, read := range restoreReadsOfEveryPlan {
		t.Run(read.step, func(t *testing.T) {
			f := newInterruptedRestore(t, false)
			f.stop(t, restoreApplyStep, stopBeforeCall)
			f.restart(t)
			f.acceptAgain(t, "restore-again", 91)
			f.crash(t, read.step, true)
			during := protocolstate.ServerFailed
			if read.step == restoreInspectStep {
				during = protocolstate.ServerRestoring
			}
			f.check(t, read.step, stoppedState{protocolstate.OperationRunning, protocolstate.StepRunning, 1, during, "unknown", f.id})
			f.restart(t)
			f.run(t)
			f.check(t, read.step, stoppedState{protocolstate.OperationSucceeded, protocolstate.StepSucceeded, 2, protocolstate.ServerStopped, "known", ""})
			f.checkSent(t, 1, 0)
		})
	}
}

// restoreChangeCase is a call that changes the world or the runtime, and the
// server while its outcome is unknown.
type restoreChangeCase struct {
	step, capability string
	during           protocolstate.ServerState
	generation       string
}

var restoreChanges = []restoreChangeCase{
	{restoreApplyStep, "game.restore", protocolstate.ServerRestoring, ""},
	{restoreStartStep, "execution.unit.start", protocolstate.ServerStarting, generationRestored},
}

// TestRestoreHoldsAfterACrashInItsWrite pins that a crash in the write still
// waits for an operator and is never sent again. A crash in the runtime start
// is covered by server_restore_start_crash_test.go.
func TestRestoreHoldsAfterACrashInItsWrite(t *testing.T) {
	for name, acted := range map[string]bool{"before the call": false, "after the call": true} {
		t.Run(name, func(t *testing.T) {
			f := newInterruptedRestore(t, true)
			f.crash(t, restoreApplyStep, acted)
			f.restart(t)
			f.run(t)
			f.checkChangeHeld(t, restoreChanges[0], acted)
		})
	}
}

func (f *interruptedRestore) checkChangeHeld(t *testing.T, change restoreChangeCase, acted bool) {
	t.Helper()
	f.check(t, change.step, stoppedState{protocolstate.OperationNeedsOperator, protocolstate.StepOutcomeUnknown, 1, change.during, "unknown", interruptedRestoreID})
	if code := errorCode(f.record(t).Error); code != "core.reconciliation.operator_required" {
		t.Errorf("hold code = %s", code)
	}
	if server := restoreTestLogicalServer(t, f.restorePlanTestFixture); server.DataGenerationID != change.generation {
		t.Errorf("data generation = %q, want %q", server.DataGenerationID, change.generation)
	}
	sent := 0
	if acted {
		sent = 1
	}
	if got := f.sent(change.capability); got != sent {
		t.Errorf("%s reached its adapter %d times, want %d", change.capability, got, sent)
	}
}

// TestRestoreInspectsAUnitThatRestartedDuringTheCrash pins that the repeated
// inspection, and not the first one, names the runtime to prove ready.
func TestRestoreInspectsAUnitThatRestartedDuringTheCrash(t *testing.T) {
	f := newInterruptedRestore(t, true)
	f.replies.restarted = true
	f.crash(t, restoreVerifyRuntimeStep, true)
	f.restart(t)
	f.run(t)
	f.checkRestored(t, restoreReadPlans[0], restoreVerifyRuntimeStep)
	if f.replies.starts != 2 {
		t.Errorf("the unit has started %d times, want its restart to count", f.replies.starts)
	}
}

// TestRepeatedRestoreReadinessProvesTheInspectedRuntime pins that a repeated
// check still needs fresh evidence of the runtime that was inspected. A unit
// that restarted during the crash is not that runtime.
func TestRepeatedRestoreReadinessProvesTheInspectedRuntime(t *testing.T) {
	for name, change := range map[string]func(*startedRuntimeReplies){
		"unit restarted during the crash": func(r *startedRuntimeReplies) { r.starts++ },
		"reply names an older runtime":    func(r *startedRuntimeReplies) { r.previous = true },
		"reply names no runtime":          func(r *startedRuntimeReplies) { r.unnamed = true },
		"reply is an old observation":     func(r *startedRuntimeReplies) { r.age = 35 * time.Second },
		// The allowance before the first dispatch would still accept this one.
		"reply is older than the repeated check": func(r *startedRuntimeReplies) { r.age = readinessClockSkew },
	} {
		t.Run(name, func(t *testing.T) {
			f := newInterruptedRestore(t, true)
			f.crash(t, restoreReadinessStep, false)
			change(f.replies)
			f.restart(t)
			f.run(t)
			f.check(t, restoreReadinessStep, stoppedState{protocolstate.OperationFailed, protocolstate.StepSucceeded, 2, protocolstate.ServerFailed, "unknown", ""})
			if code := errorCode(f.record(t).Error); code != "core.workflow.postcondition_unmet" {
				t.Errorf("failure code = %s", code)
			}
		})
	}
}

// checkRepeatRefusal checks step after attempt attempts in every server state
// that a restore can meet. Only the accepted ones may let it repeat.
func checkRepeatRefusal(t *testing.T, stepID, refusal string, attempt int, accepts []protocolstate.ServerState) {
	t.Helper()
	f := newPlannedRestoreR3Fixture(t, restoreR3ReplaceStart)
	restoreR3CompleteThrough(t, f, stepID)
	f.step(stepID).Attempt, f.step(stepID).Status = attempt, protocolstate.StepOutcomeUnknown
	for _, state := range []protocolstate.ServerState{protocolstate.ServerReady, protocolstate.ServerDegraded, protocolstate.ServerStopped, protocolstate.ServerRestoring,
		protocolstate.ServerStarting, protocolstate.ServerValidating, protocolstate.ServerFailed} {
		f.server().LifecycleState = state
		want := refusal
		if slices.Contains(accepts, state) {
			want = ""
		}
		if got := restoreR3ErrText(restoreR3Check(f, stepID)); got != want {
			t.Errorf("%s after %d attempts while %s = %q, want %q", stepID, attempt, state, got, want)
		}
	}
}

// TestRepeatedRestoreReadRequiresItsLifecycleState pins the server in which each
// read may be repeated. A read after the write accepts one state. The operation
// does not record whether a server was stopped or failed before the write, so
// the reads there accept both, and nothing that a restore moves the server to.
func TestRepeatedRestoreReadRequiresItsLifecycleState(t *testing.T) {
	stoppedOrFailed := []protocolstate.ServerState{protocolstate.ServerStopped, protocolstate.ServerFailed}
	const beforeWrite = "a repeated read before the restore write requires a server that is still stopped or failed"
	for _, tc := range []struct {
		step, refusal string
		accepts       []protocolstate.ServerState
	}{
		{restoreInspectInstanceStep, beforeWrite, stoppedOrFailed},
		{restoreCompatibilityStep, beforeWrite, stoppedOrFailed},
		{restoreInspectRuntimeStep, beforeWrite, stoppedOrFailed},
		{restoreInspectStep, `repeated restore step "inspect-restore" requires the server to be restoring`, []protocolstate.ServerState{protocolstate.ServerRestoring}},
		{restoreVerifyStoppedStep, `repeated restore step "verify-stopped" requires the server to be restoring`, []protocolstate.ServerState{protocolstate.ServerRestoring}},
		{restoreVerifyRuntimeStep, `repeated restore step "verify-runtime" requires the server to be starting`, []protocolstate.ServerState{protocolstate.ServerStarting}},
		{restoreReadinessStep, `repeated restore step "check-readiness" requires the server to be validating`, []protocolstate.ServerState{protocolstate.ServerValidating}},
	} {
		for _, attempt := range []int{1, 2} {
			checkRepeatRefusal(t, tc.step, tc.refusal, attempt, tc.accepts)
		}
	}
	// A first readback also accepts a restoring server.
	readback := store.OperationStep{StepID: restoreReadbackStepID(0), CapabilityName: "storage.object.get"}
	for attempt, want := range []string{"", beforeWrite} {
		readback.Attempt = attempt
		if got := restoreR3ErrText(checkRepeatedRestoreRead(readback, protocolstate.ServerRestoring)); got != want {
			t.Errorf("readback after %d attempts while restoring = %q, want %q", attempt, got, want)
		}
	}
}
