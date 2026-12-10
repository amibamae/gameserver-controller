package controllerruntime

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/approval"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const referenceAllowDestroyYAML = "        allow_destroy: true\n"

// TestReferenceControllerDestroysWithAnExactApproval runs server.destroy
// through a normally built controller after an offline backup. Destroy is
// refused without an approval and with an approval for another plan, runs
// once with the exact approval, binds it, and replays after a restart
// without calling any adapter.
func TestReferenceControllerDestroysWithAnExactApproval(t *testing.T) {
	requireReferenceLocalStreams(t)
	f := prepareReferenceFixture(t)
	text := f.backupConfigText(t, privateReferenceStreamRoot(t)) + referenceAllowDestroyYAML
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
	plan := approval.Plan{Action: "server.destroy", ServerID: referenceServer, EnvironmentID: referenceEnvironment,
		InstanceRef: stopped.InstanceRef, BackupID: backup.OperationID, BackupProfile: referenceStorage, DataGenerationID: stopped.DataGenerationID}
	other := plan
	other.BackupID = "another-backup"
	otherApproval := grantReferenceApproval(t, manager, other)
	exact := grantReferenceApproval(t, manager, plan)

	before := referenceCallCounts(t, f.dir)
	assertReferenceDestroyRefused(t, ctx, controller, referenceDestroyRequest(backup.OperationID, ""),
		"server.destroy requires an exact instance, backup profile, verified backup ID, and approval ID")
	assertReferenceDestroyRefused(t, ctx, controller, referenceDestroyRequest(backup.OperationID, otherApproval), approval.ErrPlanMismatch.Error())
	if after := referenceCallCounts(t, f.dir); !reflect.DeepEqual(after, before) {
		t.Fatalf("refused destroy reached adapters: %v -> %v", before, after)
	}

	destroyed := runReferenceOperation(t, ctx, controller, "server.destroy", referenceDestroyRequest(backup.OperationID, exact))
	requireReferenceServerState(t, controller, protocolstate.ServerDestroyed)
	if calls := referenceCallCapabilities(t, f.dir, "hosting", "hosting.instance.destroy"); calls != 1 {
		t.Fatalf("hosting.instance.destroy called %d times, want 1", calls)
	}
	bound, err := controller.Store.GetDestructiveApproval(exact)
	if err != nil || bound.BoundOperationID != destroyed.OperationID {
		t.Fatalf("exact approval binding = %q, %v; want %q", bound.BoundOperationID, err, destroyed.OperationID)
	}
	if unused, err := controller.Store.GetDestructiveApproval(otherApproval); err != nil || unused.BoundOperationID != "" {
		t.Fatalf("mismatched approval was bound to %q, %v", unused.BoundOperationID, err)
	}
	assertReferenceDestroyReplayAfterRestart(t, f, text, controller, destroyed)
}

func referenceDestroyRequest(backupID, approvalID string) referenceDocument {
	request := referenceDocument{"expected_instance_ref": referenceInstance(), "backup_profile": referenceStorage, "verified_backup_id": backupID}
	if approvalID != "" {
		request["approval_id"] = approvalID
	}
	return request
}

func grantReferenceApproval(t *testing.T, manager *approval.Manager, plan approval.Plan) string {
	t.Helper()
	granted, err := manager.Grant(approval.Grant{Plan: plan, Approver: "test-approver", Lifetime: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	return granted.ID
}

func assertReferenceDestroyRefused(t *testing.T, ctx context.Context, controller *Runtime, request referenceDocument, want string) {
	t.Helper()
	_, _, err := acceptReferenceOperation(t, ctx, controller, "server.destroy", request)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("server.destroy = %v, want refusal containing %q", err, want)
	}
}

func requireReferenceServerState(t *testing.T, controller *Runtime, state protocolstate.ServerState) store.LogicalServer {
	t.Helper()
	server, err := controller.Store.GetLogicalServer(referenceEnvironment, referenceServer)
	if err != nil || server.Record.LifecycleState != state {
		t.Fatalf("durable lifecycle state = %q, %v; want %q", server.Record.LifecycleState, err, state)
	}
	return server.Record
}

func referenceCallCapabilities(t *testing.T, directory, category, capability string) int {
	t.Helper()
	count := 0
	for _, call := range referenceCalls(t, directory, category) {
		if call.Capability == capability {
			count++
		}
	}
	return count
}

// assertReferenceDestroyReplayAfterRestart reopens the controller over the
// same store and replays the identical request. The replay returns the
// recorded outcome without calling an adapter.
func assertReferenceDestroyReplayAfterRestart(t *testing.T, f referenceFixture, text string, first *Runtime, original store.OperationRecord) {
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
	replay, replayed, err := acceptReferenceOperation(t, ctx, restarted, "server.destroy", request)
	if err != nil || !replayed || replay.Record.OperationID != original.OperationID {
		t.Fatalf("restarted destroy replay = id %q, replayed %v, error %v; want %q", replay.Record.OperationID, replayed, err, original.OperationID)
	}
	if replay.Record.Status != protocolstate.OperationSucceeded || !reflect.DeepEqual(replay.Record.Result, original.Result) {
		t.Fatalf("restarted replay returned a different outcome: %s %s", replay.Record.Status, replay.Record.Result)
	}
	if after := referenceCallCounts(t, f.dir); !reflect.DeepEqual(after, before) {
		t.Fatalf("replay after restart called adapters: %v -> %v", before, after)
	}
}
