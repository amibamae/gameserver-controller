package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// These tests stop the controller in the middle of one backup step and start
// it again on the same files, with a new store, engine and transfer broker.

// crashedBackup is a backup of a running server whose adapters outlive the
// controller.
type crashedBackup struct {
	resumedBackupFixture
	replies *startedRuntimeReplies
}

func newCrashedBackup(t *testing.T, resume bool) *crashedBackup {
	t.Helper()
	f := &crashedBackup{resumedBackupFixture: newLiveBackupFixture(t, true)}
	f.accept(t, resumedBackupID, resume, 83)
	f.replies = newStartingRun(f.durable, f.engine, resumedBackupID).replies
	return f
}

// crash runs the backup until the controller dies in step, before the adapter
// acts or, when acted is set, after it.
func (f *crashedBackup) crash(t *testing.T, step string, acted bool) {
	t.Helper()
	f.replies.crashAt, f.replies.acted = step, acted
	run := startingRun{store: f.durable, engine: f.engine, id: resumedBackupID, replies: f.replies}
	if !run.crashes(t) {
		t.Fatalf("the backup finished without reaching %s", step)
	}
}

// restart opens the same database and staging directory in a new controller.
func (f *crashedBackup) restart(t *testing.T) {
	t.Helper()
	if err := f.durable.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.OpenBolt(f.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	stage := f.definition.transfers.(*FileServerBackupTransferBroker)
	template, _ := newBackupPlanFixture(t, true)
	f.durable = reopened
	f.openBackupEngine(t, template)
	f.definition.transfers = &FileServerBackupTransferBroker{root: stage.root, maxStagingBytes: stage.maxStagingBytes,
		transferLifetime: stage.transferLifetime, artifactLifetime: stage.artifactLifetime}
	f.replies.adapterRuntime, f.replies.operations = f.engine.adapters, reopened
	f.engine.adapters = f.replies
	if _, err := f.engine.Recover(f.ctx); err != nil {
		t.Fatal(err)
	}
}

// finish crashes in step, restarts and runs the backup again.
func (f *crashedBackup) finish(t *testing.T, step string, acted bool) store.OperationRecord {
	t.Helper()
	f.crash(t, step, acted)
	f.restart(t)
	return f.run(t)
}

// sent counts the calls of a capability that reached its adapter.
func (f *crashedBackup) sent(capability string) int {
	count := 0
	for _, call := range f.calls {
		if call == capability {
			count++
		}
	}
	return count
}

// check requires the backup and server to have ended in these states, after
// the step ran the given number of attempts.
func (f *crashedBackup) check(t *testing.T, step string, want crashedBackupOutcome) {
	t.Helper()
	finished, err := f.durable.GetOperation(resumedBackupID)
	if err != nil {
		t.Fatal(err)
	}
	got := crashedBackupOutcome{finished.Record.Status, f.server(t).LifecycleState, operationStep(finished.Record, step).Attempt}
	if got != want {
		t.Fatalf("after a crash in %s: %+v, want %+v: %s", step, got, want, finished.Record.Error)
	}
}

// checkProvenRuntime requires the recorded inspection and readiness evidence to
// name the runtime that is running now.
func (f *crashedBackup) checkProvenRuntime(t *testing.T) {
	t.Helper()
	finished, err := f.durable.GetOperation(resumedBackupID)
	if err != nil {
		t.Fatal(err)
	}
	running := f.replies.runtime(f.replies.starts)
	for _, step := range []string{backupVerifyRuntimeStep, backupReadinessStep} {
		if named := stepFieldString(operationStep(finished.Record, step).Output, "runtime_id"); named != running {
			t.Errorf("%s names runtime %q, want %q", step, named, running)
		}
	}
}

type crashedBackupOutcome struct {
	operation protocolstate.OperationStatus
	server    protocolstate.ServerState
	attempts  int
}

// TestBackupContinuesAfterACrashInAStepProvenSafeToRetry pins every step that
// Reconcile reports safe to retry, and the start and stop that it finds done.
func TestBackupContinuesAfterACrashInAStepProvenSafeToRetry(t *testing.T) {
	readback := backupDataStepID("readback", "world")
	reads := []string{backupInspectInstanceStep, backupInspectRuntimeStep, backupDescribeDataStep, readback, backupValidateStep}
	for _, plan := range []struct {
		name   string
		resume bool
		steps  []string
		server protocolstate.ServerState
	}{
		{"resuming", true, append(slices.Clone(reads), backupVerifyRuntimeStep, backupReadinessStep), protocolstate.ServerReady},
		{"stopped", false, append(slices.Clone(reads), backupVerifyStoppedStep), protocolstate.ServerStopped},
	} {
		for _, step := range plan.steps {
			for name, acted := range map[string]bool{"before the call": false, "after the call": true} {
				t.Run(plan.name+"/"+step+"/"+name, func(t *testing.T) {
					t.Parallel()
					f := newCrashedBackup(t, plan.resume)
					f.finish(t, step, acted)
					f.check(t, step, crashedBackupOutcome{protocolstate.OperationSucceeded, plan.server, 2})
				})
			}
		}
	}
}

// TestBackupNeverRepeatsAStopOrStartThatTookEffect pins that the unit is
// stopped and started exactly once however the controller dies, that a call
// which never took effect is sent once more, and that the server is ready on
// evidence of the runtime that is running now.
func TestBackupNeverRepeatsAStopOrStartThatTookEffect(t *testing.T) {
	for _, tc := range []struct {
		name, step, capability string
		acted                  bool
		attempts               int
	}{
		{"stop not sent", backupStopRuntimeStep, "execution.unit.graceful_stop", false, 2},
		{"stop took effect", backupStopRuntimeStep, "execution.unit.graceful_stop", true, 1},
		{"start not sent", backupStartRuntimeStep, "execution.unit.start", false, 2},
		{"start took effect", backupStartRuntimeStep, "execution.unit.start", true, 1},
		{"readiness not sent", backupReadinessStep, "execution.unit.start", false, 2},
		{"readiness answered", backupReadinessStep, "execution.unit.start", true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCrashedBackup(t, true)
			f.finish(t, tc.step, tc.acted)
			f.check(t, tc.step, crashedBackupOutcome{protocolstate.OperationSucceeded, protocolstate.ServerReady, tc.attempts})
			if sent := f.sent(tc.capability); sent != 1 {
				t.Errorf("%s reached its adapter %d times, want once", tc.capability, sent)
			}
			f.checkProvenRuntime(t)
		})
	}
}

// TestBackupHoldsAfterACrashInAStepWithoutProof pins the changes that nothing
// can prove undone. They are not sent again.
func TestBackupHoldsAfterACrashInAStepWithoutProof(t *testing.T) {
	for _, tc := range []struct {
		step, capability string
		server           protocolstate.ServerState
	}{
		{backupSaveGameStep, "game.save.request", protocolstate.ServerReady},
		{backupPrepareStep, "game.backup.prepare", protocolstate.ServerBackingUp},
		{backupDataStepID("capture", "world"), "game.backup.capture", protocolstate.ServerBackingUp},
		{backupDataStepID("upload", "world"), "storage.object.put", protocolstate.ServerBackingUp},
	} {
		for name, acted := range map[string]bool{"before the call": false, "after the call": true} {
			t.Run(tc.step+"/"+name, func(t *testing.T) {
				t.Parallel()
				f := newCrashedBackup(t, true)
				held := f.finish(t, tc.step, acted)
				f.check(t, tc.step, crashedBackupOutcome{protocolstate.OperationNeedsOperator, tc.server, 1})
				if code := errorCode(held.Error); code != "core.reconciliation.operator_required" {
					t.Errorf("hold code = %s", code)
				}
				if sent := f.sent(tc.capability); acted && sent != 1 || !acted && sent != 0 {
					t.Errorf("%s reached its adapter %d times after acted=%t", tc.capability, sent, acted)
				}
			})
		}
	}
}

// TestBackupWaitsForAStartInProgress pins that a unit still starting after
// the crash is waited for, and started again only once it is proven stopped.
func TestBackupWaitsForAStartInProgress(t *testing.T) {
	for state, attempts := range map[string]int{"stopped": 2, "running": 1} {
		t.Run(state, func(t *testing.T) {
			f := newCrashedBackup(t, true)
			f.crash(t, backupStartRuntimeStep, false)
			f.runtime.state = "starting"
			f.restart(t)
			f.run(t)
			f.check(t, backupStartRuntimeStep, crashedBackupOutcome{protocolstate.OperationWaiting, protocolstate.ServerStarting, 1})
			f.runtime.state = state
			f.run(t)
			f.check(t, backupStartRuntimeStep, crashedBackupOutcome{protocolstate.OperationSucceeded, protocolstate.ServerReady, attempts})
		})
	}
}

// TestRepeatedBackupReadinessProvesTheInspectedRuntime pins that a repeated
// check still needs fresh evidence of the runtime that was inspected. A unit
// that restarted during the crash is not that runtime.
func TestRepeatedBackupReadinessProvesTheInspectedRuntime(t *testing.T) {
	for name, change := range map[string]func(*startedRuntimeReplies){
		"unit restarted during the crash": func(r *startedRuntimeReplies) { r.starts++ },
		"reply names an older runtime":    func(r *startedRuntimeReplies) { r.previous = true },
		"reply is an old observation":     func(r *startedRuntimeReplies) { r.age = 35 * time.Second },
	} {
		for _, step := range []string{backupStartRuntimeStep, backupReadinessStep} {
			if step == backupStartRuntimeStep && name == "unit restarted during the crash" {
				continue // the inspection comes after a repeated start
			}
			t.Run(step+"/"+name, func(t *testing.T) {
				t.Parallel()
				f := newCrashedBackup(t, true)
				f.crash(t, step, false)
				change(f.replies)
				f.restart(t)
				refused := f.run(t)
				f.check(t, step, crashedBackupOutcome{protocolstate.OperationFailed, protocolstate.ServerDegraded, 2})
				if code := errorCode(refused.Error); code != "core.workflow.postcondition_unmet" {
					t.Errorf("failure code = %s", code)
				}
			})
		}
	}
}

// hold records the hold that a controller without the repeated-attempt rule
// left behind: the step's outcome is unknown and its precondition was refused.
func (f *crashedBackup) hold(t *testing.T) {
	t.Helper()
	current, err := f.durable.GetOperation(resumedBackupID)
	if err != nil {
		t.Fatal(err)
	}
	held, err := f.engine.suspendPreconditionUnmet(current)
	if err != nil {
		t.Fatal(err)
	}
	if held.Record.Status != protocolstate.OperationNeedsOperator || errorCode(held.Record.Error) != "core.safety.precondition_unmet" {
		t.Fatalf("operation %s: %s, want the hold of the defect", held.Record.Status, held.Record.Error)
	}
}

// TestAuthorizedResumeContinuesABackupHeldByAnEarlierController pins that such
// a backup stays held, and would finish through the same reconciliation if a
// resume were authorized. The authorizer here accepts everything. The one a
// controller uses accepts only server.provision, so in production no resume of
// a backup exists yet.
func TestAuthorizedResumeContinuesABackupHeldByAnEarlierController(t *testing.T) {
	for _, step := range []string{backupStartRuntimeStep, backupReadinessStep} {
		t.Run(step, func(t *testing.T) {
			f := newCrashedBackup(t, true)
			f.crash(t, step, false)
			f.restart(t)
			f.hold(t)
			f.restart(t)
			if _, err := f.engine.Run(f.ctx, resumedBackupID); err == nil {
				t.Fatal("a held backup ran without an operator")
			}
			if _, err := f.engine.Resume(context.Background(), "backup-operator", resumedBackupID); err != nil {
				t.Fatal(err)
			}
			f.run(t)
			f.check(t, step, crashedBackupOutcome{protocolstate.OperationSucceeded, protocolstate.ServerReady, 2})
			if sent := f.sent("execution.unit.start"); sent != 1 {
				t.Errorf("the unit start reached its adapter %d times, want once", sent)
			}
		})
	}
}

// TestBackupStartNeedsItsStagedEvidence pins the limit on how long a backup
// can wait: without the staged bytes its validation is no longer proven, so
// the unit is not started, and readiness cannot complete the backup.
func TestBackupStartNeedsItsStagedEvidence(t *testing.T) {
	for step, want := range map[string]crashedBackupOutcome{
		backupStartRuntimeStep: {protocolstate.OperationNeedsOperator, protocolstate.ServerStarting, 1},
		backupReadinessStep:    {protocolstate.OperationFailed, protocolstate.ServerDegraded, 2},
	} {
		t.Run(step, func(t *testing.T) {
			f := newCrashedBackup(t, true)
			f.crash(t, step, false)
			f.restart(t)
			f.definition.transfers.(*FileServerBackupTransferBroker).artifactLifetime = time.Nanosecond
			f.run(t)
			f.check(t, step, want)
		})
	}
}

const (
	backupStartRefused     = "runtime resume requires a fully validated backup of the exact data generation"
	backupReadinessRefused = "readiness checks require the exact running runtime and managed instance"
)

// TestBackupAttemptRequiresItsOneLifecycleState pins that each attempt of the
// start and of the readiness check accepts exactly one server state.
func TestBackupAttemptRequiresItsOneLifecycleState(t *testing.T) {
	states := []protocolstate.ServerState{protocolstate.ServerReady, protocolstate.ServerDegraded, protocolstate.ServerStopping, protocolstate.ServerStopped,
		protocolstate.ServerBackingUp, protocolstate.ServerStarting, protocolstate.ServerValidating, protocolstate.ServerFailed}
	for _, tc := range []struct {
		step, refusal string
		attempt       int
		accepts       protocolstate.ServerState
	}{
		{backupStartRuntimeStep, backupStartRefused, 0, protocolstate.ServerBackingUp},
		{backupStartRuntimeStep, backupStartRefused, 1, protocolstate.ServerStarting},
		{backupStartRuntimeStep, backupStartRefused, 2, protocolstate.ServerStarting},
		{backupReadinessStep, backupReadinessRefused, 0, protocolstate.ServerStarting},
		{backupReadinessStep, backupReadinessRefused, 1, protocolstate.ServerValidating},
		{backupReadinessStep, backupReadinessRefused, 2, protocolstate.ServerValidating},
	} {
		f, operation := repeatedBackupStep(t, tc.step, tc.attempt)
		for _, state := range states {
			want := tc.refusal
			if state == tc.accepts {
				want = backupR3ErrText(nil)
			}
			if got := backupR3ErrText(f.checkBackupStep(operation, tc.step, state, nil, nil)); got != want {
				t.Errorf("%s with %d earlier attempts while %s = %q, want %q", tc.step, tc.attempt, state, got, want)
			}
		}
	}
}

// repeatedBackupStep completes a resuming backup up to step, which has already
// run the given number of attempts.
func repeatedBackupStep(t *testing.T, step string, attempts int) (backupPreconditionFixture, store.OperationRecord) {
	t.Helper()
	f := newBackupPreconditionFixture(t, true)
	operation := backupRefactorOperationThrough(t, f, step)
	if attempts > 0 {
		repeated := &operation.Steps[backupStepIndex(operation, step)]
		repeated.Attempt, repeated.Status = attempts, protocolstate.StepOutcomeUnknown
	}
	return f, operation
}

// TestRepeatedBackupAttemptKeepsEveryOtherCondition pins that a repeated
// attempt relaxes nothing but the server state.
func TestRepeatedBackupAttemptKeepsEveryOtherCondition(t *testing.T) {
	validateStream := "controller-side stream verification failed for " + backupValidateStep + ": staged bytes are gone"
	for _, tc := range []struct {
		name, step, want string
		state            protocolstate.ServerState
		change           func(*testing.T, *store.OperationRecord)
		server           func(*store.LogicalServer)
		streams          error
	}{
		{name: "start after a rejected validation", step: backupStartRuntimeStep, state: protocolstate.ServerStarting, want: backupStartRefused,
			change: backupR3Field(backupValidateStep, "validation_result", "invalid")},
		{name: "start of another generation", step: backupStartRuntimeStep, state: protocolstate.ServerStarting, want: backupStartRefused,
			change: backupR3Field(backupValidateStep, "data_generation_id", "other-generation")},
		{name: "start without the staged bytes", step: backupStartRuntimeStep, state: protocolstate.ServerStarting, want: validateStream,
			streams: errors.New("staged bytes are gone")},
		{name: "start of another instance", step: backupStartRuntimeStep, state: protocolstate.ServerStarting, want: store.ErrLogicalServerTargetMismatch.Error(),
			server: func(server *store.LogicalServer) { server.InstanceRef = json.RawMessage(backupOtherVM) }},
		{name: "readiness of a stopped runtime", step: backupReadinessStep, state: protocolstate.ServerValidating, want: backupReadinessRefused,
			change: backupR3Field(backupVerifyRuntimeStep, "state", "stopped")},
		{name: "readiness of another unit", step: backupReadinessStep, state: protocolstate.ServerValidating, want: backupReadinessRefused,
			change: backupR3Field(backupVerifyRuntimeStep, "unit_ref", json.RawMessage(backupOtherUnit))},
		{name: "readiness input for another instance", step: backupReadinessStep, state: protocolstate.ServerValidating, want: backupReadinessRefused,
			change: func(t *testing.T, operation *store.OperationRecord) {
				backupR3SetInputField(t, operation, backupReadinessStep, "instance_ref", json.RawMessage(backupOtherVM))
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, operation := repeatedBackupStep(t, tc.step, 1)
			if tc.change != nil {
				tc.change(t, &operation)
			}
			if got := backupR3ErrText(f.checkBackupStep(operation, tc.step, tc.state, tc.server, tc.streams)); got != tc.want {
				t.Fatalf("CheckPreconditions = %q, want %q", got, tc.want)
			}
		})
	}
}
