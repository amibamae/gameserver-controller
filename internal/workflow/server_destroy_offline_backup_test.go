package workflow

import (
	"context"
	"testing"
)

// Requirement L135 (protocol/lifecycle.md, data generations): a game-native or
// online snapshot may be used for recovery, but without an interoperable
// watermark verifier it must never authorize destruction, even when its data
// generation matches the server's current one.

const destroyOfflineBackupMessage = "verified backup was not captured offline; a game-native or online snapshot cannot authorize server.destroy"

func TestServerDestroyRefusesBackupsNotCapturedOffline(t *testing.T) {
	tests := []struct{ name, mode string }{
		{"game-native snapshot", "game_native"},
		{"online snapshot", "online"},
		{"no consistency mode", ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newServerDestroyFixture(t)
			fixture.backups.backup.ConsistencyMode = test.mode
			operation := fixture.operation.Record
			authorizations := fixture.authorizer.calls

			_, err := fixture.workflow.BuildPlan(context.Background(), operation)
			requireDestroyOfflineRefusal(t, "BuildPlan", err)
			err = fixture.workflow.CheckPreconditions(context.Background(), operation, operation.Steps[0])
			requireDestroyOfflineRefusal(t, "CheckPreconditions", err)
			if fixture.authorizer.calls != authorizations {
				t.Fatalf("approval was checked %d times for a backup that cannot authorize destruction", fixture.authorizer.calls-authorizations)
			}
		})
	}
}

func TestServerDestroyAcceptsAnOfflineBackup(t *testing.T) {
	fixture := newServerDestroyFixture(t)
	operation := fixture.operation.Record
	if _, err := fixture.workflow.BuildPlan(context.Background(), operation); err != nil {
		t.Fatalf("BuildPlan with an offline backup: %v", err)
	}
	if err := fixture.workflow.CheckPreconditions(context.Background(), operation, operation.Steps[0]); err != nil {
		t.Fatalf("CheckPreconditions with an offline backup: %v", err)
	}
}

func requireDestroyOfflineRefusal(t *testing.T, call string, err error) {
	t.Helper()
	if err == nil || err.Error() != destroyOfflineBackupMessage {
		t.Fatalf("%s = %v, want %q", call, err, destroyOfflineBackupMessage)
	}
}
