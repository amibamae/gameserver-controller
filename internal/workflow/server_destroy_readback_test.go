package workflow

import (
	"context"
	"errors"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// Issue #425: failed, corrupt, missing, or unknown backup readback must never
// authorize a destructive action.
//
// SCOPE: these tests sit at the ServerDestroyBackupResolver interface
// boundary. Main has no concrete resolver that re-reads storage (see
// docs/RECOVERY_RESOLVER_GAPS.md), so the failures below are scripted by a
// synthetic resolver. They prove the workflow's reaction to what a resolver
// reports; they do not prove any resolver actually detects corruption.

const destroyResolveWrap = "resolve verified backup for server.destroy: "

const destroyBindingMessage = "verified backup does not bind the exact server, environment, storage profile, instance, and current data generation"

// scriptedReadbackResolver returns a fixed result and error and counts calls.
type scriptedReadbackResolver struct {
	backup VerifiedServerBackup
	err    error
	calls  int
}

func (r *scriptedReadbackResolver) ResolveVerifiedServerBackup(context.Context, store.LogicalServer, string, string) (VerifiedServerBackup, error) {
	r.calls++
	return r.backup, r.err
}

type readbackCase struct {
	name   string
	backup VerifiedServerBackup
	err    error
	want   string
}

// goodDestroyBackup returns the fixture's valid offline backup.
func goodDestroyBackup(fixture serverDestroyFixture) VerifiedServerBackup {
	return fixture.backups.backup
}

func TestServerDestroyRefusesResolverReadbackErrors(t *testing.T) {
	tests := []readbackCase{
		{name: "readback error", err: errors.New("remote backup object could not be read"),
			want: destroyResolveWrap + "remote backup object could not be read"},
		{name: "checksum or size mismatch", err: errors.New("remote backup object is truncated or exceeds configured bound"),
			want: destroyResolveWrap + "remote backup object is truncated or exceeds configured bound"},
		{name: "version mismatch", err: errors.New("remote backup object version does not match requested immutable version"),
			want: destroyResolveWrap + "remote backup object version does not match requested immutable version"},
		{name: "missing object", err: errors.New("remote backup object is missing"),
			want: destroyResolveWrap + "remote backup object is missing"},
	}
	runReadbackCases(t, tests, false)
}

// A resolver that reports an error alongside an otherwise valid backup must
// still be refused: the error wins.
func TestServerDestroyRefusesResolverErrorEvenWithValidLookingBackup(t *testing.T) {
	tests := []readbackCase{{name: "error with valid backup", err: errors.New("remote backup object could not be read"),
		want: destroyResolveWrap + "remote backup object could not be read"}}
	runReadbackCases(t, tests, true)
}

func TestServerDestroyRefusesUnverifiedOrUnknownReadback(t *testing.T) {
	tests := []readbackCase{
		{name: "integrity not verified", want: destroyBindingMessage},
		{name: "unknown readback (zero value, nil error)", backup: VerifiedServerBackup{}, want: destroyBindingMessage},
		{name: "partial readback without backup ID", want: destroyBindingMessage},
		{name: "partial readback without source instance", want: destroyBindingMessage},
		{name: "partial readback without consistency mode", want: destroyOfflineBackupMessage},
	}
	runReadbackCases(t, tests, false)
}

// runReadbackCases applies each case to the fixture's resolver and proves the
// whole destroy path refuses. keepValid keeps the fixture's valid backup in the
// result instead of deriving the case's backup from it.
func runReadbackCases(t *testing.T, tests []readbackCase, keepValid bool) {
	t.Helper()
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newServerDestroyFixture(t)
			backup := readbackCaseBackup(fixture, test, keepValid)
			resolver := &scriptedReadbackResolver{backup: backup, err: test.err}
			fixture.workflow.backups = resolver
			requireDestroyRefused(t, fixture, resolver, test.want)
		})
	}
}

// readbackCaseBackup builds the backup a case's resolver reports.
func readbackCaseBackup(fixture serverDestroyFixture, test readbackCase, keepValid bool) VerifiedServerBackup {
	backup := goodDestroyBackup(fixture)
	if keepValid {
		return backup
	}
	switch test.name {
	case "integrity not verified":
		backup.IntegrityVerified = false
	case "unknown readback (zero value, nil error)":
		return VerifiedServerBackup{}
	case "partial readback without backup ID":
		backup.BackupID = ""
	case "partial readback without source instance":
		backup.SourceInstanceRef = nil
	case "partial readback without consistency mode":
		backup.ConsistencyMode = ""
	}
	return backup
}

// requireDestroyRefused proves BuildPlan, CheckPreconditions, and a full engine
// run all refuse with the exact message, without calling the approval
// authorizer, dispatching hosting.instance.destroy, or leaving the stopped state.
func requireDestroyRefused(t *testing.T, fixture serverDestroyFixture, resolver *scriptedReadbackResolver, want string) {
	t.Helper()
	operation := fixture.operation.Record
	approvals := fixture.authorizer.calls

	_, err := fixture.workflow.BuildPlan(context.Background(), operation)
	requireExactError(t, "BuildPlan", err, want)
	err = fixture.workflow.CheckPreconditions(context.Background(), operation, operation.Steps[0])
	requireExactError(t, "CheckPreconditions", err, want)
	if resolver.calls != 2 {
		t.Fatalf("resolver calls = %d, want 2 (one per check)", resolver.calls)
	}
	finished, runErr := fixture.engine.Run(context.Background(), operation.OperationID)
	if runErr == nil && finished.Record.Status == protocolstate.OperationSucceeded {
		t.Fatal("engine completed server.destroy despite a refused backup readback")
	}
	requireNoDestructiveEffect(t, fixture, approvals)
}

func requireExactError(t *testing.T, call string, err error, want string) {
	t.Helper()
	if err == nil || err.Error() != want {
		t.Fatalf("%s = %v, want %q", call, err, want)
	}
}

// requireNoDestructiveEffect asserts the approval authorizer was never called,
// no destroy was dispatched, and the server is still stopped with its instance.
func requireNoDestructiveEffect(t *testing.T, fixture serverDestroyFixture, approvals int) {
	t.Helper()
	if fixture.authorizer.calls != approvals {
		t.Fatalf("approval authorizer called %d times after a refused readback", fixture.authorizer.calls-approvals)
	}
	for _, call := range fixture.base.hosting.Calls() {
		if call.Params.Capability == "hosting.instance.destroy" {
			t.Fatal("hosting.instance.destroy was dispatched after a refused readback")
		}
	}
	server, err := fixture.base.store.GetLogicalServer(startTestEnvID, startTestServerID)
	if err != nil {
		t.Fatal(err)
	}
	if server.Record.LifecycleState != protocolstate.ServerStopped || len(server.Record.InstanceRef) == 0 {
		t.Fatalf("server state/instance = %s/%s, want stopped with its instance", server.Record.LifecycleState, server.Record.InstanceRef)
	}
}
