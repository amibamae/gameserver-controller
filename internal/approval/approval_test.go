package approval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/workflow"
)

const testInstanceRef = `{"adapter_id":"hosting.fake","environment_id":"staging","resource_kind":"instance","external_id":"vm-1"}`

var grantTime = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

// counting yields 0, 1, 2, ... so every grant in a test gets a distinct ID.
type counting struct{ next byte }

func (c *counting) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = c.next
		c.next++
	}
	return len(p), nil
}

type fixture struct {
	manager *Manager
	store   *store.BoltStore
	now     *time.Time
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	database, err := store.OpenBolt(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Error(err)
		}
	})
	now := grantTime
	manager, err := newManager(database, func() time.Time { return now }, &counting{})
	if err != nil {
		t.Fatal(err)
	}
	return fixture{manager: manager, store: database, now: &now}
}

func testServer() store.LogicalServer {
	return store.LogicalServer{ServerID: "server-1", EnvironmentID: "staging", InstanceRef: json.RawMessage(testInstanceRef),
		DataGenerationID: "gen-1", DataGenerationStatus: "known"}
}

func testBackup() workflow.VerifiedServerBackup {
	return workflow.VerifiedServerBackup{BackupID: "backup-1", ServerID: "server-1", EnvironmentID: "staging",
		StorageProfile: "wasabi-staging", DataGenerationID: "gen-1", IntegrityVerified: true}
}

func destroyPlan() Plan {
	// The instance reference is written with permuted members: the
	// fingerprint must not depend on JSON member order.
	return Plan{Action: actionDestroy, ServerID: "server-1", EnvironmentID: "staging",
		InstanceRef: json.RawMessage(`{"external_id":"vm-1","resource_kind":"instance","environment_id":"staging","adapter_id":"hosting.fake"}`),
		BackupID:    "backup-1", BackupProfile: "wasabi-staging", DataGenerationID: "gen-1"}
}

func restorePlan() Plan {
	plan := destroyPlan()
	plan.Action, plan.BackupProfile = actionRestore, ""
	return plan
}

func planning(id string) store.OperationRecord { return store.OperationRecord{OperationID: id} }

func dispatching(id string) store.OperationRecord {
	return store.OperationRecord{OperationID: id, Steps: []store.OperationStep{{StepID: "step-1"}}}
}

func (f fixture) grant(t *testing.T, plan Plan) string {
	t.Helper()
	record, err := f.manager.Grant(Grant{Plan: plan, Approver: "operator", Lifetime: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	return record.ID
}

func (f fixture) destroy(id string, operation store.OperationRecord, server store.LogicalServer, backup workflow.VerifiedServerBackup) error {
	return f.manager.AuthorizeServerDestroy(context.Background(), "actor-1", id, operation, server, backup)
}

func (f fixture) bound(t *testing.T, id string) string {
	t.Helper()
	record, err := f.store.GetDestructiveApproval(id)
	if err != nil {
		t.Fatal(err)
	}
	return record.BoundOperationID
}

func TestDestroyApprovalBindsToTheFirstDispatchingOperationOnly(t *testing.T) {
	f := newFixture(t)
	id := f.grant(t, destroyPlan())

	for _, operation := range []string{"op-1", "op-2"} {
		if err := f.destroy(id, planning(operation), testServer(), testBackup()); err != nil {
			t.Fatalf("planning check for %s = %v", operation, err)
		}
	}
	if got := f.bound(t, id); got != "" {
		t.Fatalf("planning bound the approval to %q; planning must not consume it", got)
	}
	if err := f.destroy(id, dispatching("op-1"), testServer(), testBackup()); err != nil {
		t.Fatalf("dispatch check = %v", err)
	}
	if got := f.bound(t, id); got != "op-1" {
		t.Fatalf("bound operation = %q, want op-1", got)
	}
	if err := f.destroy(id, dispatching("op-1"), testServer(), testBackup()); err != nil {
		t.Fatalf("retry by the bound operation = %v", err)
	}
	for _, operation := range []store.OperationRecord{planning("op-2"), dispatching("op-2")} {
		if err := f.destroy(id, operation, testServer(), testBackup()); !errors.Is(err, store.ErrApprovalBoundToOther) {
			t.Fatalf("reuse by op-2 (steps=%d) = %v, want %v", len(operation.Steps), err, store.ErrApprovalBoundToOther)
		}
	}
}

func TestDestroyApprovalRefusesAnyChangedPlan(t *testing.T) {
	f := newFixture(t)
	id := f.grant(t, destroyPlan())
	otherRef := json.RawMessage(strings.Replace(testInstanceRef, "vm-1", "vm-2", 1))
	tests := []struct {
		name   string
		server func(*store.LogicalServer)
		backup func(*workflow.VerifiedServerBackup)
		want   error
	}{
		{name: "other instance", server: func(s *store.LogicalServer) { s.InstanceRef = otherRef }, want: ErrPlanMismatch},
		{name: "other server", server: func(s *store.LogicalServer) { s.ServerID = "server-2" }, want: ErrPlanMismatch},
		{name: "other environment", server: func(s *store.LogicalServer) { s.EnvironmentID = "production" }, want: ErrPlanMismatch},
		{name: "no instance", server: func(s *store.LogicalServer) { s.InstanceRef = nil }, want: ErrPlanMismatch},
		{name: "other backup", backup: func(b *workflow.VerifiedServerBackup) { b.BackupID = "backup-2" }, want: ErrPlanMismatch},
		{name: "other backup profile", backup: func(b *workflow.VerifiedServerBackup) { b.StorageProfile = "wasabi-other" }, want: ErrPlanMismatch},
		{name: "newer data generation", server: func(s *store.LogicalServer) { s.DataGenerationID = "gen-2" }, want: ErrGenerationMismatch},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server, backup := testServer(), testBackup()
			if test.server != nil {
				test.server(&server)
			}
			if test.backup != nil {
				test.backup(&backup)
			}
			for _, operation := range []store.OperationRecord{planning("op-1"), dispatching("op-1")} {
				if err := f.destroy(id, operation, server, backup); !errors.Is(err, test.want) {
					t.Fatalf("check (steps=%d) = %v, want %v", len(operation.Steps), err, test.want)
				}
			}
			if got := f.bound(t, id); got != "" {
				t.Fatalf("a refused check bound the approval to %q", got)
			}
		})
	}
	if err := f.manager.AuthorizeServerRestore(context.Background(), "actor-1", id, dispatching("op-1"), testServer(), "backup-1"); !errors.Is(err, ErrPlanMismatch) {
		t.Fatalf("a destroy approval used for restore = %v, want %v", err, ErrPlanMismatch)
	}
}

func TestApprovalRefusesMissingRevokedAndExpired(t *testing.T) {
	f := newFixture(t)
	if err := f.destroy("", dispatching("op-1"), testServer(), testBackup()); !errors.Is(err, ErrApprovalRequired) {
		t.Fatalf("no approval id = %v, want %v", err, ErrApprovalRequired)
	}
	if err := f.destroy(strings.Repeat("f", 32), dispatching("op-1"), testServer(), testBackup()); !errors.Is(err, store.ErrApprovalNotFound) {
		t.Fatalf("unknown approval = %v, want %v", err, store.ErrApprovalNotFound)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := f.manager.AuthorizeServerDestroy(cancelled, "actor-1", "x", dispatching("op-1"), testServer(), testBackup()); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled check = %v, want %v", err, context.Canceled)
	}

	expiring := f.grant(t, destroyPlan())
	if err := f.destroy(expiring, dispatching("op-1"), testServer(), testBackup()); err != nil {
		t.Fatal(err)
	}
	*f.now = grantTime.Add(time.Hour)
	if err := f.destroy(expiring, dispatching("op-1"), testServer(), testBackup()); !errors.Is(err, store.ErrApprovalExpired) {
		t.Fatalf("bound approval at expiry = %v, want %v", err, store.ErrApprovalExpired)
	}

	*f.now = grantTime
	revoked := f.grant(t, destroyPlan())
	if err := f.destroy(revoked, dispatching("op-2"), testServer(), testBackup()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.RevokeDestructiveApproval(revoked, "security", grantTime); err != nil {
		t.Fatal(err)
	}
	if err := f.destroy(revoked, dispatching("op-2"), testServer(), testBackup()); !errors.Is(err, store.ErrApprovalRevoked) {
		t.Fatalf("bound approval after revoke = %v, want %v", err, store.ErrApprovalRevoked)
	}
}

// A dispatched restore clears the server's data generation before a retry
// rechecks its approval. The bound operation keeps its approval; any other
// operation, or the first binding after a generation change, is refused.
func TestRestoreApprovalSurvivesItsOwnGenerationReset(t *testing.T) {
	f := newFixture(t)
	id := f.grant(t, restorePlan())
	restore := func(operation store.OperationRecord, server store.LogicalServer) error {
		return f.manager.AuthorizeServerRestore(context.Background(), "actor-1", id, operation, server, "backup-1")
	}
	changed := testServer()
	changed.DataGenerationID = "gen-2"
	if err := restore(dispatching("op-1"), changed); !errors.Is(err, ErrGenerationMismatch) {
		t.Fatalf("first binding after a generation change = %v, want %v", err, ErrGenerationMismatch)
	}
	if err := restore(dispatching("op-1"), testServer()); err != nil {
		t.Fatalf("first restore dispatch = %v", err)
	}
	overwriting := testServer()
	overwriting.DataGenerationID, overwriting.DataGenerationStatus = "", "unknown"
	if err := restore(dispatching("op-1"), overwriting); err != nil {
		t.Fatalf("retry by the bound restore after its overwrite started = %v", err)
	}
	if err := restore(dispatching("op-2"), overwriting); !errors.Is(err, store.ErrApprovalBoundToOther) {
		t.Fatalf("another restore = %v, want %v", err, store.ErrApprovalBoundToOther)
	}
}

func TestGrantValidatesThePlanAndLifetime(t *testing.T) {
	f := newFixture(t)
	tests := map[string]Grant{
		"zero lifetime":           {Plan: destroyPlan(), Approver: "operator"},
		"too long":                {Plan: destroyPlan(), Approver: "operator", Lifetime: MaxLifetime + time.Second},
		"destroy without profile": {Plan: func() Plan { p := destroyPlan(); p.BackupProfile = ""; return p }(), Approver: "operator", Lifetime: time.Hour},
		"restore with profile":    {Plan: func() Plan { p := restorePlan(); p.BackupProfile = "x"; return p }(), Approver: "operator", Lifetime: time.Hour},
		"unknown action":          {Plan: func() Plan { p := destroyPlan(); p.Action = "server.stop"; return p }(), Approver: "operator", Lifetime: time.Hour},
		"no backup":               {Plan: func() Plan { p := destroyPlan(); p.BackupID = ""; return p }(), Approver: "operator", Lifetime: time.Hour},
		"instance not JSON":       {Plan: func() Plan { p := destroyPlan(); p.InstanceRef = json.RawMessage("{"); return p }(), Approver: "operator", Lifetime: time.Hour},
	}
	for name, request := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := f.manager.Grant(request); !errors.Is(err, ErrInvalidGrant) {
				t.Fatalf("Grant = %v, want %v", err, ErrInvalidGrant)
			}
		})
	}
	if _, err := f.manager.Grant(Grant{Plan: destroyPlan(), Lifetime: time.Hour}); !errors.Is(err, store.ErrApprovalInvalid) {
		t.Fatalf("Grant without an approver = %v, want %v", err, store.ErrApprovalInvalid)
	}
	record, err := f.manager.Grant(Grant{Plan: destroyPlan(), Approver: "operator", Lifetime: MaxLifetime})
	if err != nil || record.ID != "101112131415161718191a1b1c1d1e1f" || !record.ExpiresAt.Equal(grantTime.Add(MaxLifetime)) || record.DataGenerationID != "gen-1" {
		t.Fatalf("Grant = %+v, %v", record, err)
	}
	if _, err := newManager(nil, time.Now, bytes.NewReader(nil)); err == nil || err.Error() != "approval store, clock and randomness are required" {
		t.Fatalf("newManager without a store = %v", err)
	}
}

func TestApprovalErrorMessages(t *testing.T) {
	for err, want := range map[error]string{
		ErrApprovalRequired:   "this destructive operation requires an approval_id",
		ErrPlanMismatch:       "the approval does not match this exact plan",
		ErrGenerationMismatch: "the server's data generation changed after approval",
		ErrInvalidGrant:       "invalid approval grant",
	} {
		if err.Error() != want {
			t.Fatalf("error = %q, want %q", err.Error(), want)
		}
	}
}
