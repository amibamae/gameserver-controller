package workflow

import (
	"context"
	"encoding/json"
	"os"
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

// A successful last adapter call is not a committed backup. Change one
// staged byte after validation and require completion to check it again.
func TestBackupRechecksStagedBytesBeforeCompletion(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	f := newBackupEngineEvidence(t, ctx, false)
	advanceBackupThroughFinalInspection(t, ctx, f)
	resolver, err := NewStoredDestroyBackupResolver(f.durable, f.definition.schemas, destroyStoredBackupProfile())
	if err != nil {
		t.Fatal(err)
	}
	requireUnpublished := func() {
		t.Helper()
		server, err := f.durable.GetLogicalServer(startTestEnvID, startTestServerID)
		if err != nil {
			t.Fatal(err)
		}
		got, err := resolver.ResolveVerifiedServerBackup(ctx, server.Record, server.Record.StorageProfile, backupEngineID)
		assertStoredDestroyEvidence(t, got, server.Record, err, "selected operation is not a completed backup of this server and environment")
	}
	requireUnpublished()
	corruptValidatedReadback(t, f)
	finished, err := f.engine.Run(ctx, backupEngineID)
	if err != nil {
		t.Fatal(err)
	}
	problem := decodeObject(finished.Record.Error)
	if finished.Record.Status != protocolstate.OperationFailed || problem["code"] != "core.workflow.postcondition_unmet" ||
		problem["message"] != "Completed adapter steps did not satisfy the operation's required postconditions." {
		t.Fatalf("changed staged bytes ended %s: %s", finished.Record.Status, finished.Record.Error)
	}
	if _, ok := decodeObject(finished.Record.Result)["operation_data"]; ok {
		t.Fatal("failed completion published a backup")
	}
	requireUnpublished()
	f.assertBackupCalls(t)
	f.assertStoppedGeneration(t)
}

func advanceBackupThroughFinalInspection(t *testing.T, ctx context.Context, f *backupEngineEvidence) {
	t.Helper()
	accepted, err := f.durable.GetOperation(backupEngineID)
	if err != nil {
		t.Fatal(err)
	}
	for range len(accepted.Record.Steps) + 2 {
		next, err := f.engine.Advance(ctx, backupEngineID)
		if err != nil {
			t.Fatal(err)
		}
		if next.Record.Status != protocolstate.OperationRunning || len(next.Record.Result) != 0 {
			t.Fatalf("expected an unpublished backup, got %s: %s", next.Record.Status, next.Record.Error)
		}
		if allStepsComplete(next.Record) {
			if err := f.definition.ValidateCompletion(ctx, next.Record); err != nil {
				t.Fatalf("original completion evidence: %v", err)
			}
			return
		}
	}
	t.Fatal("backup did not finish its adapter steps")
}

func corruptValidatedReadback(t *testing.T, f *backupEngineEvidence) {
	t.Helper()
	broker := f.definition.transfers.(*FileServerBackupTransferBroker)
	path, _, err := broker.streamPaths(backupEngineID, backupDataStepID("readback", "world"), 1, "world")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != backupEngineWorld {
		t.Fatalf("unexpected staged readback before corruption: %q, %v", data, err)
	}
	data[0] ^= 1
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
