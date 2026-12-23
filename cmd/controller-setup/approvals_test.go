//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/approval"
	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/workflow"
)

const approvalInstanceRef = `{"adapter_id":"hosting.fake","environment_id":"staging","resource_kind":"instance","external_id":"vm-1"}`

func TestApprovalCommandValidationOrder(t *testing.T) {
	const grantFlags = "--action server.destroy --environment staging --server server-1 --instance vm-1 --backup backup-1 --backup-profile p --approver alex --expires-in 1h"
	tests := []struct {
		name, args string
		isRoot     bool
		want       string
	}{
		{name: "no subcommand", args: "", want: "invalid command"},
		{name: "unknown subcommand", args: "approve --database db", want: "invalid command"},
		{name: "no database", args: "show --approval-id x", want: "--database must name the existing controller database"},
		{name: "grant missing flags", args: "grant --database db --action server.destroy", want: "grant requires --action, --environment, --server, --instance, --backup, --approver and --expires-in"},
		{name: "grant with approval id", args: "grant --database db --approval-id x " + grantFlags, want: "grant does not accept --approval-id or --confirm-approval-id"},
		{name: "revoke with grant flags", args: "revoke --database db --approval-id x --confirm-approval-id x --server server-1", want: "revoke accepts only --database, --approval-id and --confirm-approval-id"},
		{name: "revoke unconfirmed", args: "revoke --database db --approval-id x --confirm-approval-id y", want: "revoke requires --approval-id and --confirm-approval-id with the exact same identifier"},
		{name: "show with confirmation", args: "show --database db --approval-id x --confirm-approval-id x", want: "show accepts only --database and --approval-id"},
		{name: "show without id", args: "show --database db", want: "show accepts only --database and --approval-id"},
		{name: "list with id", args: "list --database db --approval-id x", want: "list accepts only --database"},
		{name: "list with confirmation", args: "list --database db --confirm-approval-id x", want: "list accepts only --database"},
		{name: "list with grant flags", args: "list --database db --server server-1", want: "list accepts only --database"},
		{name: "list not root", args: "list --database db", want: "approval administration requires local administrator privileges"},
		{name: "list missing database file", args: "list --database missing-dir/db", isRoot: true, want: "controller database directory must be an existing directory, not a symlink"},
		{name: "not root", args: "show --database db --approval-id x", want: "approval administration requires local administrator privileges"},
		{name: "missing database file", args: "grant --database missing-dir/db " + grantFlags, isRoot: true, want: "controller database directory must be an existing directory, not a symlink"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			err := runApprovalCommand(strings.Fields(test.args), &stdout, &stderr, test.isRoot, 1001)
			if err == nil || err.Error() != test.want {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
			if stdout.Len() != 0 {
				t.Fatalf("a refused command wrote %q", stdout.String())
			}
			if test.want == "invalid command" && !strings.Contains(stderr.String(), approvalUsage) {
				t.Fatalf("usage not printed for an invalid command: %q", stderr.String())
			}
		})
	}
}

func TestApprovalPlanRequiresTheCurrentInstance(t *testing.T) {
	options := approvalOptions{action: "server.destroy", instanceID: "vm-1", backupID: "backup-1", backupProfile: "wasabi-staging"}
	server := store.LogicalServer{ServerID: "server-1", EnvironmentID: "staging", InstanceRef: json.RawMessage(approvalInstanceRef), DataGenerationID: "gen-1"}
	plan, err := options.plan(server)
	if err != nil {
		t.Fatal(err)
	}
	want := approval.Plan{Action: "server.destroy", ServerID: "server-1", EnvironmentID: "staging", InstanceRef: server.InstanceRef,
		BackupID: "backup-1", BackupProfile: "wasabi-staging", DataGenerationID: "gen-1"}
	if plan.Action != want.Action || plan.ServerID != want.ServerID || plan.EnvironmentID != want.EnvironmentID ||
		!bytes.Equal(plan.InstanceRef, want.InstanceRef) || plan.BackupID != want.BackupID {
		t.Fatalf("plan = %+v, want %+v", plan, want)
	}
	if plan.BackupProfile != want.BackupProfile || plan.DataGenerationID != want.DataGenerationID {
		t.Fatalf("plan = %+v, want %+v", plan, want)
	}

	for name, test := range map[string]struct {
		ref  string
		want string
	}{
		"no instance":      {ref: "", want: "the logical server has no current instance to approve"},
		"malformed ref":    {ref: "{", want: "the logical server has no current instance to approve"},
		"no external id":   {ref: `{"adapter_id":"hosting.fake"}`, want: "the logical server has no current instance to approve"},
		"another instance": {ref: strings.Replace(approvalInstanceRef, "vm-1", "vm-2", 1), want: `--instance "vm-1" does not match the server's current instance "vm-2"`},
	} {
		t.Run(name, func(t *testing.T) {
			changed := server
			changed.InstanceRef = json.RawMessage(test.ref)
			if _, err := options.plan(changed); err == nil || err.Error() != test.want {
				t.Fatalf("plan error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestApprovalGrantRefusesAnUnknownServerAndLifetime(t *testing.T) {
	database := createExistingDatabase(t)
	base := "grant --database " + database + " --action server.destroy --environment staging --server server-1 --instance vm-1 --backup backup-1 --backup-profile p --approver alex --expires-in "
	for lifetime, want := range map[string]string{
		"1h":   "load logical server server-1 in staging: " + store.ErrLogicalServerNotFound.Error(),
		"soon": "--expires-in must be a Go duration of at most 24h",
	} {
		var stdout, stderr bytes.Buffer
		err := runApprovalCommand(strings.Fields(base+lifetime), &stdout, &stderr, true, 0)
		if err == nil || err.Error() != want {
			t.Fatalf("grant with --expires-in %s = %v, want %q", lifetime, err, want)
		}
		if !errors.Is(err, store.ErrLogicalServerNotFound) && lifetime == "1h" {
			t.Fatalf("grant error does not wrap the store error: %v", err)
		}
	}
}

func TestApprovalShowAndRevokeAfterExactConfirmation(t *testing.T) {
	database := createExistingDatabase(t)
	db, err := store.OpenBolt(database)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := approval.NewManager(db)
	if err != nil {
		t.Fatal(err)
	}
	granted, err := manager.Grant(approval.Grant{Plan: approval.Plan{Action: "server.destroy", ServerID: "server-1", EnvironmentID: "staging",
		InstanceRef: json.RawMessage(approvalInstanceRef), BackupID: "backup-1", BackupProfile: "p", DataGenerationID: "gen-1"},
		Approver: "alex (uid 0)", Lifetime: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	shown := showApproval(t, database, granted.ID)
	if shown.ID != granted.ID || shown.PlanFingerprint != granted.PlanFingerprint || shown.RevokedAt != nil {
		t.Fatalf("show = %+v, want the granted approval", shown)
	}
	var stdout, stderr bytes.Buffer
	args := []string{"revoke", "--database", database, "--approval-id", granted.ID, "--confirm-approval-id", granted.ID}
	if err := runApprovalCommand(args, &stdout, &stderr, true, 0); err != nil || stdout.String() != "Approval revoked.\n" {
		t.Fatalf("revoke = %q, %v", stdout.String(), err)
	}
	if revoked := showApproval(t, database, granted.ID); revoked.RevokedAt == nil || revoked.RevokedBy != "uid-0" {
		t.Fatalf("show after revoke = %+v, want revoked by uid-0", revoked)
	}

	stdout.Reset()
	missing := strings.Repeat("e", 32)
	err = runApprovalCommand([]string{"show", "--database", database, "--approval-id", missing}, &stdout, &stderr, true, 0)
	if !errors.Is(err, store.ErrApprovalNotFound) || stdout.Len() != 0 {
		t.Fatalf("show of an unknown approval = %q, %v; want %v", stdout.String(), err, store.ErrApprovalNotFound)
	}
}

func showApproval(t *testing.T, database, id string) store.DestructiveApprovalRecord {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if err := runApprovalCommand([]string{"show", "--database", database, "--approval-id", id}, &stdout, &stderr, true, 0); err != nil {
		t.Fatalf("show: %v; stderr=%s", err, stderr.String())
	}
	var record store.DestructiveApprovalRecord
	if err := json.Unmarshal(stdout.Bytes(), &record); err != nil {
		t.Fatalf("show output %q: %v", stdout.String(), err)
	}
	return record
}

// definedServerStore serves one logical server over a real approval store,
// standing in for a server that a full lifecycle run would have provisioned.
type definedServerStore struct {
	*store.BoltStore
	server store.LogicalServer
}

func (s definedServerStore) GetLogicalServer(environmentID, serverID string) (store.StoredLogicalServer, error) {
	if environmentID != s.server.EnvironmentID || serverID != s.server.ServerID {
		return store.StoredLogicalServer{}, store.ErrLogicalServerNotFound
	}
	return store.StoredLogicalServer{Record: s.server, Revision: 1}, nil
}

func TestApprovalGrantBindsTheStoredServerAndPrintsThePlan(t *testing.T) {
	db, err := store.OpenBolt(createExistingDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	server := store.LogicalServer{ServerID: "server-1", EnvironmentID: "staging", InstanceRef: json.RawMessage(approvalInstanceRef), DataGenerationID: "gen-1"}
	options := approvalOptions{action: "server.destroy", environmentID: "staging", serverID: "server-1", instanceID: "vm-1",
		backupID: "backup-1", backupProfile: "wasabi-staging", approver: "alex", expiresIn: "2h"}
	var stdout bytes.Buffer
	before := time.Now().UTC()
	if err := options.grant(definedServerStore{BoltStore: db, server: server}, &stdout, 0); err != nil {
		t.Fatal(err)
	}
	var printed approvalGrantOutput
	if err := json.Unmarshal(stdout.Bytes(), &printed); err != nil {
		t.Fatalf("grant output %q: %v", stdout.String(), err)
	}
	if printed.Action != "server.destroy" || printed.ServerID != "server-1" || printed.EnvironmentID != "staging" ||
		!sameJSON(t, printed.InstanceRef, server.InstanceRef) {
		t.Fatalf("printed plan target = %+v", printed)
	}
	if printed.BackupID != "backup-1" || printed.BackupProfile != "wasabi-staging" || printed.DataGenerationID != "gen-1" || printed.Approver != "alex (uid 0)" {
		t.Fatalf("printed plan details = %+v", printed)
	}
	if lifetime := printed.ExpiresAt.Sub(printed.CreatedAt); lifetime != 2*time.Hour || printed.CreatedAt.Before(before.Add(-time.Second)) {
		t.Fatalf("printed lifetime %s from %s", lifetime, printed.CreatedAt)
	}
	stored, err := db.GetDestructiveApproval(printed.ApprovalID)
	if err != nil || stored.PlanFingerprint != printed.PlanFingerprint || stored.BoundOperationID != "" {
		t.Fatalf("stored approval = %+v, %v", stored, err)
	}

	manager, err := approval.NewManager(db)
	if err != nil {
		t.Fatal(err)
	}
	other := server
	other.InstanceRef = json.RawMessage(strings.Replace(approvalInstanceRef, "vm-1", "vm-2", 1))
	operation := store.OperationRecord{OperationID: "op-1", Steps: []store.OperationStep{{StepID: "destroy"}}}
	backup := workflowBackup()
	if err := manager.AuthorizeServerDestroy(context.Background(), "actor", printed.ApprovalID, operation, other, backup); !errors.Is(err, approval.ErrPlanMismatch) {
		t.Fatalf("granted approval used for another instance = %v, want %v", err, approval.ErrPlanMismatch)
	}
	if err := manager.AuthorizeServerDestroy(context.Background(), "actor", printed.ApprovalID, operation, server, backup); err != nil {
		t.Fatalf("granted approval for the exact plan = %v", err)
	}
}

func workflowBackup() workflow.VerifiedServerBackup {
	return workflow.VerifiedServerBackup{BackupID: "backup-1", ServerID: "server-1", EnvironmentID: "staging",
		StorageProfile: "wasabi-staging", DataGenerationID: "gen-1", IntegrityVerified: true}
}

func sameJSON(t *testing.T, left, right json.RawMessage) bool {
	t.Helper()
	var a, b bytes.Buffer
	if err := json.Compact(&a, left); err != nil {
		t.Fatal(err)
	}
	if err := json.Compact(&b, right); err != nil {
		t.Fatal(err)
	}
	return bytes.Equal(a.Bytes(), b.Bytes())
}

// dispatch routes the approvals subcommand to runApprovalCommand. An empty
// approvals command fails before any privilege or host check, so this runs
// the same way on every platform.
func TestDispatchRoutesApprovalsToTheApprovalCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := dispatch([]string{"approvals"}, &stdout, &stderr)
	if !errors.Is(err, errInvalidApprovalCommand) || !strings.Contains(stderr.String(), approvalUsage) || stdout.Len() != 0 {
		t.Fatalf("dispatch approvals = %v, stdout %q, stderr %q; want the approvals usage", err, stdout.String(), stderr.String())
	}
}
