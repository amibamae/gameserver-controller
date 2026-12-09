package workflow

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

func TestServerDestroyUsesBackupVerifiedByWorkflow(t *testing.T) {
	base := runBackupForDestroy(t, false)
	profiles := destroyStoredBackupProfile()
	backup, err := NewStoredDestroyBackupResolver(base.store, base.schemas, profiles)
	if err != nil {
		t.Fatal(err)
	}
	finished, authorizer := runScenarioDestroyWithBackup(t, base, backup, backupEngineID, profiles)
	requireScenarioSucceeded(t, finished, 4)
	if got := stepFieldString(stepField(finished.Record.Result, "operation_data"), "verified_backup_id"); got != backupEngineID {
		t.Fatalf("destroy result names backup %q, want %q", got, backupEngineID)
	}
	if authorizer.calls != 2 {
		t.Fatalf("destroy checked approval %d times, want planning and dispatch checks", authorizer.calls)
	}
	if calls := countCapability([]*fakeadapter.Scripted{base.hosting}, "hosting.instance.destroy"); calls != 1 {
		t.Fatalf("provider destroy calls = %d, want 1", calls)
	}
	requireScenarioServer(t, base, protocolstate.ServerDestroyed, nil, backupEngineGeneration)
}

func TestServerDestroyRefusesBackupWithCorruptWorkflowReadback(t *testing.T) {
	base := runBackupForDestroy(t, true)
	profiles := destroyStoredBackupProfile()
	backup, err := NewStoredDestroyBackupResolver(base.store, base.schemas, profiles)
	if err != nil {
		t.Fatal(err)
	}
	authorizer := &testServerDestroyAuthorizer{}
	workflow, err := NewServerDestroyWorkflow(base.store, base.registry, base.schemas, profiles, backup, authorizer)
	if err != nil {
		t.Fatal(err)
	}
	operation := scenarioDestroyOperation(t, base, backupEngineID)
	steps, err := workflow.BuildPlan(t.Context(), operation)
	const wantError = "resolve verified backup for server.destroy: selected operation is not a completed backup of this server and environment"
	if err == nil || err.Error() != wantError || len(steps) != 0 {
		t.Fatalf("destroy plan for corrupt backup = %d steps, %v", len(steps), err)
	}
	if authorizer.calls != 0 || len(base.hosting.Calls()) != 0 {
		t.Fatal("corrupt backup reached approval or a hosting call")
	}
	requireScenarioServer(t, base, protocolstate.ServerStopped, json.RawMessage(startTestInstance), backupEngineGeneration)
}

func runBackupForDestroy(t *testing.T, corrupt bool) serverStartFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	evidence := newBackupEngineEvidence(t, ctx, corrupt)
	completed, err := evidence.engine.Run(ctx, backupEngineID)
	if err != nil {
		t.Fatal(err)
	}
	if corrupt {
		assertBackupEngineCorrupt(t, completed.Record)
	} else {
		assertBackupEngineVerified(t, completed.Record)
	}
	evidence.assertStoppedGeneration(t)
	base := newServerStartFixture(t, true, adapter.OutcomeCompleted, "active")
	base.store = evidence.durable
	return base
}
