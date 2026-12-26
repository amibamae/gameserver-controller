package workflow

import (
	"cmp"
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const (
	resumedBackupID  = "backup-resumed"
	followUpBackupID = "backup-after-resume"

	incompleteBackupError = "resolve verified backup for server.destroy: selected operation is not a completed backup of this server and environment"
)

// backupEngineRuntime is a live game runtime for the backup engine fixture:
// it saves, stops and starts, and reports ready only when healthy.
type backupEngineRuntime struct {
	state    string
	healthy  bool
	instance string // provider state; empty means active
}

func (r *backupEngineRuntime) reply(capability string, input map[string]any, now string) (map[string]any, bool) {
	if r == nil {
		return nil, false
	}
	switch capability {
	case "hosting.instance.inspect":
		return map[string]any{"instance_ref": input["instance_ref"], "state": cmp.Or(r.instance, "active"), "observed_at": now}, true
	case "execution.unit.inspect":
		output := map[string]any{"unit_ref": input["unit_ref"], "state": r.state, "observed_at": now}
		if r.state == "running" {
			output["runtime_id"] = startTestRuntimeID
		}
		return output, true
	case "game.save.request":
		return map[string]any{"target": input["target"], "release_id": input["release_id"], "outcome": "confirmed", "observed_at": now, "saved_at": now}, true
	case "execution.unit.graceful_stop":
		r.state = "stopped"
		return map[string]any{"unit_ref": input["unit_ref"], "outcome": "completed", "state": r.state, "observed_at": now}, true
	case "execution.unit.start":
		r.state = "running"
		return map[string]any{"unit_ref": input["unit_ref"], "outcome": "completed", "state": r.state, "observed_at": now}, true
	case "game.readiness.check":
		return r.readiness(input, now), true
	}
	return nil, false
}

func (r *backupEngineRuntime) readiness(input map[string]any, now string) map[string]any {
	check := map[string]any{"check_id": "paper.started", "check_version": "1", "result": "pass", "observed_at": now}
	if !r.healthy {
		check["result"], check["reason_code"] = "fail", "paper_start_timeout"
	}
	return map[string]any{"server_id": input["server_id"], "environment_id": input["environment_id"], "instance_ref": input["instance_ref"],
		"game_release_id": input["game_release_id"], "observed_at": now, "runtime_id": startTestRuntimeID, "check_results": []any{check}}
}

// A live backup stops the runtime and starts it again. When that runtime
// misses its readiness checks, the server is degraded but running on a new
// data generation, so the next offline backup must be able to stop and
// capture it. Every other operation refuses a degraded server.
func TestServerBackupCanFollowAResumeThatFailedReadiness(t *testing.T) {
	f := newResumedBackupFixture(t, false)
	if resumed := f.run(t); resumed.Status != protocolstate.OperationFailed || operationStep(resumed, backupStartRuntimeStep).Status != protocolstate.StepSucceeded {
		t.Fatalf("resumed backup ended %s with start %s, want a failure after the start: %s", resumed.Status, operationStep(resumed, backupStartRuntimeStep).Status, resumed.Error)
	}
	degraded := f.server(t)
	if degraded.LifecycleState != protocolstate.ServerDegraded || degraded.DataGenerationStatus != "known" {
		t.Fatalf("server after the failed resume = %s with %s generation, want degraded/known", degraded.LifecycleState, degraded.DataGenerationStatus)
	}
	if want := backupNextGenerationID(resumedBackupID, backupEngineGeneration); degraded.DataGenerationID != want {
		t.Fatalf("generation after the failed resume = %q, want %q from the start dispatch", degraded.DataGenerationID, want)
	}

	f.accept(t, followUpBackupID, false, 84)
	followUp := f.run(t)
	if followUp.Status != protocolstate.OperationSucceeded || stepFieldString(stepField(followUp.Result, "operation_data"), "data_generation_id") != degraded.DataGenerationID {
		t.Fatalf("follow-up backup ended %s: %s %s, want generation %q captured", followUp.Status, followUp.Error, followUp.Result, degraded.DataGenerationID)
	}
	stopped := f.server(t)
	if stopped.LifecycleState != protocolstate.ServerStopped || stopped.DataGenerationID != degraded.DataGenerationID || stopped.DataGenerationStatus != "known" {
		t.Fatalf("server after the follow-up backup = %s with %q (%s), want stopped with the captured known generation",
			stopped.LifecycleState, stopped.DataGenerationID, stopped.DataGenerationStatus)
	}
	if err := f.planDestroy(t, resumedBackupID); err == nil || err.Error() != incompleteBackupError {
		t.Fatalf("destroy plan with the backup whose resume failed = %v, want %s", err, incompleteBackupError)
	}
	if err := f.planDestroy(t, followUpBackupID); err != nil {
		t.Fatalf("destroy plan with the follow-up backup = %v, want it accepted", err)
	}
}

// A degraded server whose game or instance is down cannot be saved. The
// backup must fail without a change and release the server lock, so the next
// backup can run once the game is running again.
func TestServerBackupOfADownServerReleasesTheLock(t *testing.T) {
	const unitDown = "The exact execution unit was not confirmed running, so the game cannot save; the backup changed nothing."
	for _, test := range []struct{ name, runtime, instance, message string }{
		{"crashed runtime", "failed", "active", unitDown},
		{"stopped runtime", "stopped", "active", unitDown},
		{"restarting runtime", "starting", "active", unitDown},
		{"stopped instance", "running", "stopped", "The exact provider instance is not active; the backup changed nothing."},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newResumedBackupFixture(t, false)
			f.run(t)
			before := f.server(t)
			f.runtime.state, f.runtime.instance = test.runtime, test.instance

			f.accept(t, "backup-while-down", false, 85)
			refused := f.run(t)
			if refused.Status != protocolstate.OperationFailed || operationStep(refused, backupSaveGameStep).Attempt != 0 {
				t.Fatalf("backup of a down server ended %s after %d saves: %s", refused.Status, operationStep(refused, backupSaveGameStep).Attempt, refused.Error)
			}
			if got := stepFieldString(refused.Error, "message"); got != test.message {
				t.Fatalf("refusal message = %q, want %q", got, test.message)
			}
			if after := f.server(t); !reflect.DeepEqual(after, before) {
				t.Fatalf("refused backup changed the server: %+v, want %+v", after, before)
			}

			f.runtime.state, f.runtime.instance = "running", "active"
			f.accept(t, followUpBackupID, false, 84)
			if followUp := f.run(t); followUp.Status != protocolstate.OperationSucceeded {
				t.Fatalf("backup after the game came back ended %s: %s", followUp.Status, followUp.Error)
			}
		})
	}
}

// A resumed server runs on a generation that no backup holds yet, so the
// backup that resumed it can never authorize its destruction.
func TestServerBackupResumeDoesNotLeaveItsBackupCurrent(t *testing.T) {
	f := newResumedBackupFixture(t, true)
	resumed := f.run(t)
	ready := f.server(t)
	if resumed.Status != protocolstate.OperationSucceeded || ready.LifecycleState != protocolstate.ServerReady {
		t.Fatalf("resumed backup ended %s with the server %s: %s", resumed.Status, ready.LifecycleState, resumed.Error)
	}
	captured := stepFieldString(stepField(resumed.Result, "operation_data"), "data_generation_id")
	if captured != backupEngineGeneration || ready.DataGenerationID == captured || ready.DataGenerationStatus != "known" {
		t.Fatalf("backup captured %q and the ready server has %q (%s), want the original generation captured and a new known one",
			captured, ready.DataGenerationID, ready.DataGenerationStatus)
	}

	seedLifecycleTransitions(t, f.durable, f.template.ProtocolVersion, "resume-test-stop",
		protocolstate.ServerDraining, protocolstate.ServerStopping, protocolstate.ServerStopped)
	if err := f.planDestroy(t, resumedBackupID); err == nil || err.Error() != staleDestroyBackupError {
		t.Fatalf("destroy plan with the backup that resumed the server = %v, want %s", err, staleDestroyBackupError)
	}
}

type resumedBackupFixture struct {
	*backupEngineEvidence
	ctx      context.Context
	template store.OperationRecord
	path     string // the bolt file, so a test can close and reopen it
}

// newResumedBackupFixture accepts a resuming backup of a ready server whose
// restarted runtime passes readiness only when healthy.
func newResumedBackupFixture(t *testing.T, healthy bool) resumedBackupFixture {
	t.Helper()
	f := newLiveBackupFixture(t, healthy)
	f.accept(t, resumedBackupID, true, 83)
	return f
}

// newLiveBackupFixture has a ready server and no backup yet.
func newLiveBackupFixture(t *testing.T, healthy bool) resumedBackupFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	template, operation := newBackupPlanFixture(t, true)
	path := filepath.Join(t.TempDir(), "controller.db")
	f := resumedBackupFixture{ctx: ctx, template: operation, path: path, backupEngineEvidence: &backupEngineEvidence{
		durable: openBackupEngineStore(t, path, operation.ProtocolVersion), runtime: &backupEngineRuntime{state: "running", healthy: healthy}}}
	seedLifecycleTransitions(t, f.durable, operation.ProtocolVersion, "resume-test-start",
		protocolstate.ServerStarting, protocolstate.ServerValidating, protocolstate.ServerReady)
	f.openBackupEngine(t, template)
	return f
}

func (f resumedBackupFixture) accept(t *testing.T, backupID string, resume bool, proof byte) {
	t.Helper()
	f.backupID = backupID
	operation := f.template
	operation.RequestSnapshot.Parameters = mustMarshal(t, map[string]any{"backup_profile": "profile-1", "resume_after_backup": resume})
	f.acceptBackup(t, f.ctx, operation, proof)
}

func (f resumedBackupFixture) run(t *testing.T) store.OperationRecord {
	t.Helper()
	finished, err := f.engine.Run(f.ctx, f.backupID)
	if err != nil {
		t.Fatal(err)
	}
	return finished.Record
}

func (f resumedBackupFixture) server(t *testing.T) store.LogicalServer {
	t.Helper()
	stored, err := f.durable.GetLogicalServer(startTestEnvID, startTestServerID)
	if err != nil {
		t.Fatal(err)
	}
	return stored.Record
}

// planDestroy plans server.destroy with the stored backup and the real
// stored-backup resolver.
func (f resumedBackupFixture) planDestroy(t *testing.T, backupID string) error {
	t.Helper()
	base := newServerStartFixture(t, true, adapter.OutcomeCompleted, "active")
	base.store = f.durable
	profiles := destroyStoredBackupProfile()
	backup, err := NewStoredDestroyBackupResolver(base.store, base.schemas, profiles)
	if err != nil {
		t.Fatal(err)
	}
	destroy, err := NewServerDestroyWorkflow(base.store, base.registry, base.schemas, profiles, backup, &testServerDestroyAuthorizer{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = destroy.BuildPlan(t.Context(), scenarioDestroyOperation(t, base, backupID))
	return err
}
