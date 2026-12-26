package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// These tests run provision, a resuming backup and a starting restore through
// the real engine and store, and change only what the adapters report about
// the runtime that the operation started.

// errControllerCrash ends a run as a controller crash does: the step is
// durably claimed and nothing about its outcome is recorded.
var errControllerCrash = fmt.Errorf("controller crashed")

// startedRuntimeReplies gives every unit start a new runtime identity, as an
// execution adapter does, and reports it from unit inspections and readiness
// checks. The other fields falsify the readiness evidence or crash the run.
type startedRuntimeReplies struct {
	adapterRuntime
	operations *store.BoltStore
	id         string
	starts     int
	// previous makes readiness name the runtime before the last start.
	previous bool
	// unnamed omits runtime_id, as an adapter at capability version 1 may.
	unnamed bool
	// age is how long before its recorded dispatch a readiness evaluation was
	// made. A slow run cannot make such an evaluation look fresher.
	age time.Duration
	// crashAt is the step whose next call crashes the controller, before the
	// adapter acts or, when acted is set, after it. The unit restarts before
	// the controller is back when restarted is set.
	crashAt          string
	acted, restarted bool
}

func (r *startedRuntimeReplies) runtime(starts int) string { return fmt.Sprintf("runtime-%d", starts) }

func (r *startedRuntimeReplies) Invoke(ctx context.Context, adapterID string, request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	crashes := request.Params.RequestContext.StepID == r.crashAt
	if crashes && !r.acted {
		r.crash()
	}
	response, err := r.adapterRuntime.Invoke(ctx, adapterID, request)
	if err != nil {
		return response, err
	}
	switch request.Params.Capability {
	case "execution.unit.start":
		r.starts++
	case "execution.unit.inspect":
		response.Result.Output, err = r.inspection(response.Result.Output)
	case "game.readiness.check":
		response.Result.Output, err = r.readiness(response.Result.Output)
	}
	if crashes {
		r.crash()
	}
	return response, err
}

func (r *startedRuntimeReplies) crash() {
	r.crashAt = ""
	if r.restarted {
		r.starts++
	}
	panic(errControllerCrash)
}

func (r *startedRuntimeReplies) inspection(raw json.RawMessage) (json.RawMessage, error) {
	output := decodeObject(raw)
	if output["state"] == "running" && !r.unnamed {
		output["runtime_id"] = r.runtime(r.starts)
	}
	return json.Marshal(output)
}

func (r *startedRuntimeReplies) readiness(raw json.RawMessage) (json.RawMessage, error) {
	output := decodeObject(raw)
	output["runtime_id"] = r.runtime(r.starts)
	if r.previous {
		output["runtime_id"] = r.runtime(r.starts - 1)
	}
	if r.unnamed {
		delete(output, "runtime_id")
	}
	named, err := json.Marshal(output)
	if err != nil {
		return nil, err
	}
	observed, err := r.observed()
	if err != nil {
		return nil, err
	}
	return stampReadinessObservation(named, observed)
}

// observed is now, or age before the recorded dispatch of the readiness step.
func (r *startedRuntimeReplies) observed() (time.Time, error) {
	if r.age == 0 {
		return time.Now().UTC(), nil
	}
	operation, err := r.operations.GetOperation(r.id)
	if err != nil {
		return time.Time{}, err
	}
	for _, step := range operation.Record.Steps {
		if step.CapabilityName == "game.readiness.check" && step.StartedAt != nil {
			return step.StartedAt.Add(-r.age), nil
		}
	}
	return time.Time{}, fmt.Errorf("the readiness check of %s has no recorded dispatch", r.id)
}

// startingRun is one accepted operation that starts a unit and then proves it
// ready.
type startingRun struct {
	store   *store.BoltStore
	engine  *Engine
	id      string
	replies *startedRuntimeReplies
}

func newStartingRun(operations *store.BoltStore, engine *Engine, id string) startingRun {
	replies := &startedRuntimeReplies{adapterRuntime: engine.adapters, operations: operations, id: id}
	engine.adapters = replies
	return startingRun{store: operations, engine: engine, id: id, replies: replies}
}

// run finishes the operation, and starts it again after a crash as the
// restarted controller does.
func (r startingRun) run(t *testing.T) store.OperationRecord {
	t.Helper()
	if r.crashes(t) {
		if _, err := r.engine.Recover(context.Background()); err != nil {
			t.Fatal(err)
		}
		if r.crashes(t) {
			t.Fatal("the controller crashed twice")
		}
	}
	finished, err := r.store.GetOperation(r.id)
	if err != nil {
		t.Fatal(err)
	}
	return finished.Record
}

func (r startingRun) crashes(t *testing.T) (crashed bool) {
	t.Helper()
	defer func() {
		if cause := recover(); cause != nil {
			if cause != errControllerCrash {
				panic(cause)
			}
			crashed = true
		}
	}()
	if _, err := r.engine.Run(context.Background(), r.id); err != nil {
		t.Fatal(err)
	}
	return false
}

func (r startingRun) server(t *testing.T) store.LogicalServer {
	t.Helper()
	operation, err := r.store.GetOperation(r.id)
	if err != nil {
		t.Fatal(err)
	}
	server, err := r.store.GetLogicalServer(operation.Record.Target.EnvironmentID, operation.Record.Target.ServerID)
	if err != nil {
		t.Fatal(err)
	}
	return server.Record
}

// agedCapacity records readiness as if the slot had been reserved minutes
// ago, as in a real provision. The fixture reserves it just before the run,
// and the store refuses a readiness time earlier than the reservation.
type agedCapacity struct{ ProvisionCapacityStore }

func (c agedCapacity) RecordCapacityReady(serverID, environmentID, instanceID string, readyAt time.Time) (store.CapacityReservation, error) {
	return c.ProvisionCapacityStore.RecordCapacityReady(serverID, environmentID, instanceID, readyAt.Add(time.Minute))
}

// newStartingProvision scripts each planned call with the output that the
// completed provision fixture records for its step. The outputs are built after
// the slot is reserved, because the store refuses an earlier observation.
func newStartingProvision(t *testing.T) startingRun {
	t.Helper()
	f := newProvisionPlanFixture(t)
	return scriptStartingProvision(t, f, acceptProvisionForFaults(t, f))
}

func scriptStartingProvision(t *testing.T, f provisionPlanFixture, engine *Engine) startingRun {
	t.Helper()
	completed := provisionR3Complete(t, false)
	fakes := map[string]*fakeadapter.Scripted{"hosting.fake": f.hosting, "execution.fake": f.execution, "game.paper": f.game}
	for _, step := range completed.operation.Steps {
		scriptCompleted(t, fakes[step.AdapterID], step.CapabilityName, step.Output)
	}
	f.workflow.capacity = agedCapacity{f.store}
	return newStartingRun(f.store, engine, f.operation.OperationID)
}

func newStartingBackup(t *testing.T) startingRun {
	t.Helper()
	f := newResumedBackupFixture(t, true)
	return newStartingRun(f.durable, f.engine, resumedBackupID)
}

func newStartingRestore(t *testing.T) startingRun {
	t.Helper()
	return newEditedStartingRestore(t, nil)
}

func newEditedStartingRestore(t *testing.T, editPlan func([]store.OperationStep)) startingRun {
	t.Helper()
	f := newRestorePlanTestFixture(t)
	f.editPlan = editPlan
	operation, plan := f.defaultPlan(t)
	f.verifyBackupStream(t, operation, plan)
	accepted, engine := f.acceptRestore(t, `{"backup_id":"backup-1","replace_existing_data":true,"approval_id":"approval-1","start_after_restore":true}`)
	f.scriptRestore(t, accepted)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	unit := func(state string) map[string]any {
		return map[string]any{"unit_ref": json.RawMessage(startTestUnit), "state": state, "observed_at": now}
	}
	started := unit("running")
	started["outcome"] = "completed"
	checks := []any{}
	for _, check := range f.profile.RequiredReadinessChecks {
		checks = append(checks, map[string]any{"check_id": check.CheckID, "check_version": check.CheckVersion, "result": "pass", "observed_at": now})
	}
	scriptCompleted(t, f.execution, "execution.unit.inspect", mustMarshal(t, unit("stopped")), mustMarshal(t, unit("running")))
	scriptCompleted(t, f.execution, "execution.unit.start", mustMarshal(t, started))
	scriptCompleted(t, f.gameScript, "game.readiness.check", mustMarshal(t, map[string]any{"server_id": startTestServerID, "environment_id": startTestEnvID,
		"instance_ref": json.RawMessage(startTestInstance), "game_release_id": f.profile.GameReleaseID, "observed_at": now, "check_results": checks}))
	return newStartingRun(f.operationStore, engine, accepted.OperationID)
}

// scriptCompleted scripts one completed reply for each output, in order.
func scriptCompleted(t *testing.T, fake *fakeadapter.Scripted, capability string, outputs ...json.RawMessage) {
	t.Helper()
	replies := make([]fakeadapter.Reply, 0, len(outputs))
	for _, output := range outputs {
		replies = append(replies, fakeadapter.Reply{Outcome: adapter.OutcomeCompleted, Output: output, ObservedAt: time.Now().UTC()})
	}
	if err := fake.SetScript(capability, replies...); err != nil {
		t.Fatal(err)
	}
}

// startingWorkflow is a workflow that proves readiness after a unit start,
// and what a refused readiness leaves behind.
type startingWorkflow struct {
	name               string
	build              func(*testing.T) startingRun
	inspect, readiness string
	refused            protocolstate.ServerState
	refusedGeneration  string
}

func startingWorkflows() []startingWorkflow {
	return []startingWorkflow{
		{name: "provision", build: newStartingProvision, inspect: provisionInspectUnitStep, readiness: provisionReadinessStep,
			refused: protocolstate.ServerDegraded, refusedGeneration: "known"},
		{name: "backup resume", build: newStartingBackup, inspect: backupVerifyRuntimeStep, readiness: backupReadinessStep,
			refused: protocolstate.ServerDegraded, refusedGeneration: "known"},
		{name: "restore start", build: newStartingRestore, inspect: restoreVerifyRuntimeStep, readiness: restoreReadinessStep,
			refused: protocolstate.ServerFailed, refusedGeneration: "unknown"},
	}
}

// checkReady requires the operation to have succeeded with a ready server.
func (w startingWorkflow) checkReady(t *testing.T, run startingRun) {
	t.Helper()
	finished, server := run.run(t), run.server(t)
	if finished.Status != protocolstate.OperationSucceeded || server.LifecycleState != protocolstate.ServerReady {
		t.Fatalf("operation %s, server %s; want succeeded and ready: %s", finished.Status, server.LifecycleState, finished.Error)
	}
}

// checkRefused requires the unproven readiness to have failed the operation
// and left the server in the workflow's failed-readiness state, still bound
// to its instance.
func (w startingWorkflow) checkRefused(t *testing.T, run startingRun) {
	t.Helper()
	finished, server := run.run(t), run.server(t)
	if finished.Status != protocolstate.OperationFailed || errorCode(finished.Error) != "core.workflow.postcondition_unmet" {
		t.Fatalf("operation %s, server %s; want failed with core.workflow.postcondition_unmet: %s", finished.Status, server.LifecycleState, finished.Error)
	}
	if server.LifecycleState != w.refused || server.DataGenerationStatus != w.refusedGeneration || server.DataGenerationID == "" {
		t.Errorf("server = %s with generation %q (%s), want %s with a generation that is %s",
			server.LifecycleState, server.DataGenerationID, server.DataGenerationStatus, w.refused, w.refusedGeneration)
	}
	if len(server.InstanceRef) == 0 {
		t.Error("the server lost its provider instance")
	}
}

func TestReadinessMustProveTheRuntimeTheOperationStarted(t *testing.T) {
	for _, workflow := range startingWorkflows() {
		for _, tc := range []struct {
			name              string
			previous, unnamed bool
			age               time.Duration
			refused           bool
		}{
			{name: "started runtime"},
			{name: "observed within the skew allowance", age: 20 * time.Second},
			{name: "previous runtime", previous: true, refused: true},
			{name: "runtime not reported", unnamed: true, refused: true},
			{name: "observed before the dispatch", age: 35 * time.Second, refused: true},
		} {
			t.Run(workflow.name+"/"+tc.name, func(t *testing.T) {
				run := workflow.build(t)
				run.replies.previous, run.replies.unnamed, run.replies.age = tc.previous, tc.unnamed, tc.age
				if tc.refused {
					workflow.checkRefused(t, run)
				} else {
					workflow.checkReady(t, run)
				}
			})
		}
	}
}

// crashCase is one call that a controller crash cuts short.
type crashCase struct {
	name, step       string
	acted, restarted bool
	previous         bool
	attempts         int
	held             protocolstate.ServerState
}

func (tc crashCase) build(t *testing.T, workflow startingWorkflow) startingRun {
	t.Helper()
	run := workflow.build(t)
	run.replies.crashAt, run.replies.acted, run.replies.restarted, run.replies.previous = tc.step, tc.acted, tc.restarted, tc.previous
	return run
}

func checkAttempts(t *testing.T, run startingRun, tc crashCase) {
	t.Helper()
	finished, err := run.store.GetOperation(run.id)
	if err != nil {
		t.Fatal(err)
	}
	if attempt := operationStep(finished.Record, tc.step).Attempt; attempt != tc.attempts {
		t.Errorf("step %s ran %d attempts, want %d", tc.step, attempt, tc.attempts)
	}
}

// TestReadinessAfterACrashProvesTheRunningRuntime cuts a call short and lets
// the restarted controller finish the operation. The unit inspection that
// counts is the last one, also when the unit restarted by itself meanwhile.
func TestReadinessAfterACrashProvesTheRunningRuntime(t *testing.T) {
	workflows := startingWorkflows()
	provision, backup := workflows[0], workflows[1]
	for _, tc := range []struct {
		workflow startingWorkflow
		crashCase
	}{
		{provision, crashCase{name: "readiness", step: provisionReadinessStep, attempts: 2}},
		{provision, crashCase{name: "readiness of the previous runtime", step: provisionReadinessStep, previous: true, attempts: 2}},
		{provision, crashCase{name: "inspection of a restarted unit", step: provisionInspectUnitStep, restarted: true, attempts: 2}},
		{provision, crashCase{name: "inspection of a restarted unit, readiness of the first", step: provisionInspectUnitStep, restarted: true, previous: true, attempts: 2}},
		{backup, crashCase{name: "inspection of a restarted unit", step: backupVerifyRuntimeStep, acted: true, restarted: true, attempts: 2}},
		{backup, crashCase{name: "inspection of a restarted unit, readiness of the first", step: backupVerifyRuntimeStep, acted: true, restarted: true, previous: true, attempts: 2}},
		{backup, crashCase{name: "start that took effect", step: backupStartRuntimeStep, acted: true, attempts: 1}},
		{backup, crashCase{name: "start that took effect, readiness of the previous runtime", step: backupStartRuntimeStep, acted: true, previous: true, attempts: 1}},
	} {
		t.Run(tc.workflow.name+"/"+tc.name, func(t *testing.T) {
			run := tc.build(t, tc.workflow)
			if tc.previous {
				tc.workflow.checkRefused(t, run)
			} else {
				tc.workflow.checkReady(t, run)
			}
			checkAttempts(t, run, tc.crashCase)
		})
	}
}

// TestCrashThatHoldsTheOperationNeverReachesReadinessTwice pins the calls that
// are not repeated: the operation waits for an operator, so the readiness
// evidence of a backup or restore is always that of a first attempt.
func TestCrashThatHoldsTheOperationNeverReachesReadinessTwice(t *testing.T) {
	workflows := startingWorkflows()
	backup, restore := workflows[1], workflows[2]
	for _, tc := range []struct {
		workflow startingWorkflow
		crashCase
	}{
		{backup, crashCase{name: "start", step: backupStartRuntimeStep, attempts: 1, held: protocolstate.ServerStarting}},
		{backup, crashCase{name: "readiness", step: backupReadinessStep, attempts: 1, held: protocolstate.ServerValidating}},
		{restore, crashCase{name: "readiness", step: restoreReadinessStep, attempts: 1, held: protocolstate.ServerValidating}},
	} {
		t.Run(tc.workflow.name+"/"+tc.name, func(t *testing.T) {
			run := tc.build(t, tc.workflow)
			held, server := run.run(t), run.server(t)
			if held.Status != protocolstate.OperationNeedsOperator || server.LifecycleState != tc.held {
				t.Fatalf("operation %s, server %s; want needs_operator and %s: %s", held.Status, server.LifecycleState, tc.held, held.Error)
			}
			checkAttempts(t, run, tc.crashCase)
		})
	}
}

// TestBackupCanFollowAResumeProvenByTheWrongRuntime pins that a refused resume
// leaves a server that the next backup can stop and capture.
func TestBackupCanFollowAResumeProvenByTheWrongRuntime(t *testing.T) {
	f := newResumedBackupFixture(t, true)
	run := newStartingRun(f.durable, f.engine, resumedBackupID)
	run.replies.previous = true
	if refused := run.run(t); refused.Status != protocolstate.OperationFailed {
		t.Fatalf("resumed backup ended %s, want failed", refused.Status)
	}
	f.accept(t, followUpBackupID, false, 84)
	if followUp := f.run(t); followUp.Status != protocolstate.OperationSucceeded {
		t.Fatalf("follow-up backup ended %s: %s", followUp.Status, followUp.Error)
	}
	if server := f.server(t); server.LifecycleState != protocolstate.ServerStopped {
		t.Errorf("server = %s after the follow-up backup, want stopped", server.LifecycleState)
	}
}

// TestRefusedProvisionKeepsItsInstance pins that a provision whose readiness is
// refused still holds the capacity slot of its running instance.
func TestRefusedProvisionKeepsItsInstance(t *testing.T) {
	run := newStartingProvision(t)
	run.replies.previous = true
	refused := run.run(t)
	if refused.Status != protocolstate.OperationFailed {
		t.Fatalf("provision ended %s, want failed", refused.Status)
	}
	created, err := provisionCreateStepOutput(refused)
	if err != nil {
		t.Fatal(err)
	}
	if server := run.server(t); !equalJSON(server.InstanceRef, created.InstanceRef) {
		t.Errorf("server instance = %s, want %s", server.InstanceRef, created.InstanceRef)
	}
	slot, err := run.store.GetCapacityReservation(run.id)
	if err != nil {
		t.Fatal(err)
	}
	if slot.State != store.CapacityActive || slot.ProviderInstanceID != "vm-r3" || !slot.ReadyAt.IsZero() {
		t.Errorf("capacity slot = %s for %q ready at %v, want active for vm-r3 and never ready", slot.State, slot.ProviderInstanceID, slot.ReadyAt)
	}
}
