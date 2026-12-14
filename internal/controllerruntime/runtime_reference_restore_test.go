package controllerruntime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/approval"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const (
	referenceRestoreYAML = `        restore:
          compatibility_check_ids: [paper.world-format]
          restore_check_ids: [paper.level-dat]
`
	referenceRestoredWorldFile = "restored-world.bin"
	referenceRestoreOutputFile = "restore-output.json"
	// referenceRejectRestoreFile makes the scripted game adapter reject restores.
	referenceRejectRestoreFile = "restore-rejected"
)

// TestReferenceControllerRestoresWithAnExactApproval runs server.restore
// through a normally built controller after an offline backup. The backup
// object is read back through a durable storage step and streamed to the
// game. Planning refuses restore without replace_existing_data, and request
// validation refuses it without an approval_id, and planning refuses an
// approval for another plan, before any adapter call.
// Restore runs once with the exact approval, binds it before
// game.restore, and replays after a restart without adapter calls.
func TestReferenceControllerRestoresWithAnExactApproval(t *testing.T) {
	requireReferenceLocalStreams(t)
	f := prepareReferenceFixture(t)
	text := f.backupConfigText(t, privateReferenceStreamRoot(t)) + referenceRestoreYAML
	controller := f.openConfig(t, text)
	cleanupReferenceController(t, controller)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	t.Cleanup(cancel)
	controller.StartRunner(ctx, func(message string, fields map[string]any) { t.Logf("runner: %s %v", message, fields) })

	provisionReferenceBackupServer(t, ctx, controller)
	runReferenceOperation(t, ctx, controller, "server.stop", referenceDocument{"drain": false})
	backup := runReferenceBackup(t, ctx, controller)
	stopped := requireReferenceServerState(t, controller, protocolstate.ServerStopped)

	manager, err := approval.NewManager(controller.Store)
	if err != nil {
		t.Fatal(err)
	}
	plan := approval.Plan{Action: "server.restore", ServerID: referenceServer, EnvironmentID: referenceEnvironment,
		InstanceRef: stopped.InstanceRef, BackupID: backup.OperationID, DataGenerationID: stopped.DataGenerationID}
	other := plan
	other.BackupID = "another-backup"
	otherApproval := grantReferenceApproval(t, manager, other)
	exact := grantReferenceApproval(t, manager, plan)

	before := referenceCallCounts(t, f.dir)
	for _, refused := range []struct {
		request referenceDocument
		want    string
	}{
		{referenceDocument{"backup_id": backup.OperationID},
			"restore target is not confirmed empty; replace_existing_data=true and explicit approval are required"},
		{referenceDocument{"backup_id": backup.OperationID, "replace_existing_data": true}, "invalid operation request: validate operation request"},
		{referenceRestoreRequest(backup.OperationID, otherApproval), "authorize exact server.restore request: " + approval.ErrPlanMismatch.Error()},
	} {
		_, _, err := acceptReferenceOperation(t, ctx, controller, "server.restore", refused.request)
		if err == nil || !strings.Contains(err.Error(), refused.want) {
			t.Fatalf("server.restore %v = %v, want refusal containing %q", refused.request, err, refused.want)
		}
	}
	if after := referenceCallCounts(t, f.dir); !reflect.DeepEqual(after, before) {
		t.Fatalf("refused restore reached adapters: %v -> %v", before, after)
	}

	restored := runReferenceOperation(t, ctx, controller, "server.restore", referenceRestoreRequest(backup.OperationID, exact))
	server := requireReferenceServerState(t, controller, protocolstate.ServerStopped)
	if want := "restore-" + restored.OperationID; server.DataGenerationID != want {
		t.Fatalf("restored data generation = %q, want %q", server.DataGenerationID, want)
	}
	assertReferenceRestoredBytes(t, f.dir)
	bound, err := controller.Store.GetDestructiveApproval(exact)
	if err != nil || bound.BoundOperationID != restored.OperationID {
		t.Fatalf("exact approval binding = %q, %v; want %q", bound.BoundOperationID, err, restored.OperationID)
	}
	if unused, err := controller.Store.GetDestructiveApproval(otherApproval); err != nil || unused.BoundOperationID != "" {
		t.Fatalf("mismatched restore approval was bound to %q, %v", unused.BoundOperationID, err)
	}
	assertReferenceReplayAfterRestart(t, f, text, controller, restored)
}

func referenceRestoreRequest(backupID, approvalID string) referenceDocument {
	return referenceDocument{"backup_id": backupID, "replace_existing_data": true, "approval_id": approvalID, "start_after_restore": false}
}

// assertReferenceRestoredBytes checks that the game received the exact
// backed-up bytes once, after one storage readback.
func assertReferenceRestoredBytes(t *testing.T, directory string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(directory, referenceRestoredWorldFile))
	if err != nil || string(data) != referenceBackupWorld {
		t.Fatalf("restored world = %q, %v; want the backed-up bytes", data, err)
	}
	if calls := referenceCallCapabilities(t, directory, "game", "game.restore"); calls != 1 {
		t.Fatalf("game.restore called %d times, want 1", calls)
	}
}

// assertReferenceReplayAfterRestart reopens the controller over the same
// store and replays the identical request. The replay returns the recorded
// outcome without calling an adapter.
func assertReferenceReplayAfterRestart(t *testing.T, f referenceFixture, text string, first *Runtime, original store.OperationRecord) {
	t.Helper()
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	before := referenceCallCounts(t, f.dir)
	restarted := f.openConfig(t, text)
	cleanupReferenceController(t, restarted)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var request referenceDocument
	if err := json.Unmarshal(original.RequestSnapshot.Parameters, &request); err != nil {
		t.Fatal(err)
	}
	replay, replayed, err := acceptReferenceOperation(t, ctx, restarted, original.OperationType, request)
	if err != nil || !replayed || replay.Record.OperationID != original.OperationID {
		t.Fatalf("restarted %s replay = id %q, replayed %v, error %v; want %q", original.OperationType, replay.Record.OperationID, replayed, err, original.OperationID)
	}
	if replay.Record.Status != protocolstate.OperationSucceeded || !reflect.DeepEqual(replay.Record.Result, original.Result) {
		t.Fatalf("restarted replay returned a different outcome: %s %s", replay.Record.Status, replay.Record.Result)
	}
	if after := referenceCallCounts(t, f.dir); !reflect.DeepEqual(after, before) {
		t.Fatalf("replay after restart called adapters: %v -> %v", before, after)
	}
}

// checkCompatibility reports the target release compatible with the backup
// for every required check.
func (p *referenceProvider) checkCompatibility(_ adapter.RequestContext, input referenceDocument, now string) (referenceDocument, error) {
	manifest, _ := input["source_manifest"].(map[string]any)
	release, _ := input["target_release"].(map[string]any)
	game, _ := manifest["game"].(map[string]any)
	return referenceDocument{"backup_id": manifest["backup_id"], "environment_id": manifest["environment_id"],
		"data_generation_id": manifest["data_generation_id"], "source_game_adapter_id": game["adapter_id"],
		"source_game_version": game["version"], "target_game_adapter_id": release["game_adapter_id"],
		"target_release_id": release["release_id"], "target_game_version": release["game_version"],
		"compatibility_status": "compatible", "observed_at": now,
		"check_results": referenceCheckResults(input, "compatible", now)}, nil
}

// requireNoRunningUnit accepts a fresh VM that has no unit yet.
func (p *referenceProvider) requireNoRunningUnit() error {
	if !referenceFileExists(p.directory, filepath.Base(p.unitPath())) {
		return nil
	}
	return p.requireStoppedUnit()
}

// restoreWorld refuses a running unit, requires the exact backed-up bytes, then
// records the restored world and the output restore.inspect reports.
func (p *referenceProvider) restoreWorld(ctx adapter.RequestContext, input referenceDocument, now string) (referenceDocument, error) {
	if err := p.requireNoRunningUnit(); err != nil {
		return nil, err
	}
	data, err := readReferenceStream(ctx)
	if err != nil {
		return nil, err
	}
	if string(data) != referenceBackupWorld {
		return nil, errors.New("game restore did not receive the exact backed-up bytes")
	}
	if err := os.WriteFile(filepath.Join(p.directory, referenceRestoredWorldFile), data, 0o600); err != nil {
		return nil, err
	}
	backup, _ := input["source_backup"].(map[string]any)
	source, _ := backup["operation_data"].(map[string]any)
	output := referenceDocument{"backup_id": source["backup_id"], "environment_id": source["environment_id"],
		"source_data_generation_id": source["data_generation_id"], "target": input["target"],
		"target_data_generation_id": input["target_data_generation_id"], "outcome": "restored", "observed_at": now,
		"restore_execution_ref": referenceDocument{"adapter_id": referenceGame, "environment_id": referenceEnvironment,
			"resource_kind": "restore-execution", "external_id": "restore-reference-1"},
		"validation_checks": referenceCheckResults(input, "pass", now)}
	if _, err := os.Stat(filepath.Join(p.directory, referenceRejectRestoreFile)); err == nil {
		output["outcome"] = "rejected"
		output["validation_checks"] = referenceCheckResults(input, "fail", now)
	}
	return output, referenceWriteJSON(filepath.Join(p.directory, referenceRestoreOutputFile), output)
}

func (p *referenceProvider) inspectRestore(_ adapter.RequestContext, _ referenceDocument, now string) (referenceDocument, error) {
	var output referenceDocument
	if err := referenceReadJSON(filepath.Join(p.directory, referenceRestoreOutputFile), &output); err != nil {
		return nil, err
	}
	output["observed_at"] = now
	return output, nil
}

func referenceCheckResults(input referenceDocument, result, now string) []referenceDocument {
	ids, _ := input["required_check_ids"].([]any)
	checks := make([]referenceDocument, 0, len(ids))
	for _, id := range ids {
		check := referenceDocument{"check_id": id, "result": result, "observed_at": now}
		if result == "compatible" {
			check["check_version"] = "1"
		}
		checks = append(checks, check)
	}
	return checks
}
