package controllerruntime_test

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/approval"
	runtime "github.com/amibamae/gameserver-controller/internal/controllerruntime"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

// sentReferenceSubmission is an accepted submission and its operation ID.
type sentReferenceSubmission struct {
	submission referenceSubmission
	id         string
}

// TestManagementRunsTheSevenStandardOperations runs the seven standard
// operations through the management API of one normally built controller:
// define, provision, stop, start, stop, backup, restore, backup and
// destroy. Restore and destroy each use an exact local approval. After a
// restart, every submission replays its recorded operation without calling
// an adapter.
func TestManagementRunsTheSevenStandardOperations(t *testing.T) {
	fixture := runtime.NewManagementReferenceFixture(t)
	controller, text := fixture.OpenFullLifecycle(t)
	h := serveReferenceHTTP(t, controller)
	// Accepting server.backup also needs storage.backup.write.
	h.issueKey(t, append(slices.Clone(referenceLifecyclePermissions), "server.backup", "storage.backup.write", "server.restore", "server.destroy"))
	var sent []sentReferenceSubmission
	run := func(submission referenceSubmission, expected protocolstate.ServerState) string {
		id := h.runSubmission(t, submission, expected)
		sent = append(sent, sentReferenceSubmission{submission, id})
		return id
	}
	for _, step := range []struct {
		operation string
		expected  protocolstate.ServerState
	}{
		{"server.define", protocolstate.ServerUnprovisioned},
		{"server.provision", protocolstate.ServerReady},
		{"server.stop", protocolstate.ServerStopped},
		{"server.start", protocolstate.ServerReady},
	} {
		run(standardReferenceSubmission(t, step.operation), step.expected)
	}
	stop := standardReferenceSubmission(t, "server.stop")
	stop.key += "-again"
	run(stop, protocolstate.ServerStopped)
	backup := standardReferenceSubmission(t, "server.backup")
	firstBackup := run(backup, protocolstate.ServerStopped)

	restoreApproval := grantReferencePlanApproval(t, h.controller, "server.restore", firstBackup, "")
	run(referenceSubmission{"server.restore", "reference-server.restore",
		runtime.ManagementReferenceRestoreRequest(t, firstBackup, restoreApproval)}, protocolstate.ServerStopped)
	backup.key += "-after-restore"
	secondBackup := run(backup, protocolstate.ServerStopped)

	destroyApproval := grantReferencePlanApproval(t, h.controller, "server.destroy", secondBackup, runtime.ManagementReferenceStorage)
	run(referenceSubmission{"server.destroy", "reference-server.destroy",
		runtime.ManagementReferenceDestroyRequest(t, secondBackup, destroyApproval)}, protocolstate.ServerDestroyed)

	assertReferenceAuditTrail(t, h.controller, sent)
	h.close(t)
	assertReferenceReplaysAfterRestart(t, fixture, text, h.secret, sent)
}

// assertReferenceAuditTrail requires one accepted and one finished audit
// event for every submission, in order and under the actor of its operation.
func assertReferenceAuditTrail(t *testing.T, controller *runtime.Runtime, sent []sentReferenceSubmission) {
	t.Helper()
	events, err := controller.Store.ListOperationAuditEvents(0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var got, want []string
	for _, event := range events {
		got = append(got, fmt.Sprint(event.Action, event.OperationID, event.OperationType, event.ActorID, event.Status))
	}
	for _, submission := range sent {
		stored, err := controller.Store.GetOperation(submission.id)
		if err != nil {
			t.Fatal(err)
		}
		operation := fmt.Sprint(submission.id, submission.submission.operation, stored.Record.ActorID)
		want = append(want, "operation.accepted"+operation+"pending", "operation.finished"+operation+"succeeded")
	}
	if !slices.Equal(got, want) {
		t.Fatalf("audit trail = %q, want %q", got, want)
	}
}

// grantReferencePlanApproval grants an approval for action on the
// reference server's current instance and data generation.
func grantReferencePlanApproval(t *testing.T, controller *runtime.Runtime, action, backupID, backupProfile string) string {
	t.Helper()
	server, err := controller.Store.GetLogicalServer(runtime.ManagementReferenceEnvironment, runtime.ManagementReferenceServer)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := approval.NewManager(controller.Store)
	if err != nil {
		t.Fatal(err)
	}
	granted, err := manager.Grant(approval.Grant{Plan: approval.Plan{Action: action, ServerID: server.Record.ServerID,
		EnvironmentID: server.Record.EnvironmentID, InstanceRef: server.Record.InstanceRef, BackupID: backupID,
		BackupProfile: backupProfile, DataGenerationID: server.Record.DataGenerationID}, Approver: "test-approver", Lifetime: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	return granted.ID
}

// assertReferenceReplaysAfterRestart reopens the controller over the same
// store and resends every submission with its key and body. Each returns
// its recorded operation, and no adapter is called.
func assertReferenceReplaysAfterRestart(t *testing.T, fixture runtime.ManagementReferenceFixture, text, secret string, sent []sentReferenceSubmission) {
	t.Helper()
	before := fixture.CallCounts(t)
	restarted := serveReferenceHTTP(t, fixture.Reopen(t, text))
	restarted.secret = secret
	for _, previous := range sent {
		response := restarted.send(t, previous.submission)
		if response.Code != http.StatusAccepted || response.Header().Get("Location") != "/v1/operations/"+previous.id {
			t.Fatalf("restarted %s replay = HTTP %d at %q, want operation %s", previous.submission.operation, response.Code,
				response.Header().Get("Location"), previous.id)
		}
	}
	if after := fixture.CallCounts(t); !reflect.DeepEqual(after, before) {
		t.Fatalf("replays after restart called adapters: %v -> %v", before, after)
	}
}
