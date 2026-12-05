package workflow

import (
	"context"
	"encoding/json"
	"testing"
)

func TestServerDestroyRefusesBackupOutsideServerStorageProfile(t *testing.T) {
	fixture := newServerDestroyFixture(t)
	operation := fixture.operation.Record
	parameters := destroyR3Parameters()
	parameters.BackupProfile = "other-verified-storage"
	request, err := json.Marshal(parameters)
	if err != nil {
		t.Fatal(err)
	}
	operation.RequestSnapshot.Parameters = request
	fixture.backups.backup.StorageProfile = parameters.BackupProfile
	approvals := fixture.authorizer.calls

	ctx := context.Background()
	steps, err := fixture.workflow.BuildPlan(ctx, operation)
	if err == nil || err.Error() != destroyR3BackupMismatch || len(steps) != 0 {
		t.Errorf("BuildPlan with another storage profile returned %d steps, error %v", len(steps), err)
	}
	err = fixture.workflow.CheckPreconditions(ctx, operation, operation.Steps[0])
	if err == nil || err.Error() != destroyR3BackupMismatch {
		t.Errorf("CheckPreconditions with another storage profile returned %v, want %q", err, destroyR3BackupMismatch)
	}
	if fixture.authorizer.calls != approvals {
		t.Errorf("approval checked %d times for a backup outside the server's storage profile", fixture.authorizer.calls-approvals)
	}
}
