package workflow

import (
	"errors"
	"reflect"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// Save the exact successful write for a worker that retries after losing
// its reply. Both attempts go through the real Bolt lifecycle transaction.
type backupPublicationStore struct {
	*store.BoltStore
	retry func() error
}

func (s *backupPublicationStore) UpdateOperationAndLogicalServer(opRev uint64, op store.OperationRecord, serverRev uint64, server store.LogicalServer) (store.StoredOperation, store.StoredLogicalServer, error) {
	saved, updated, err := s.BoltStore.UpdateOperationAndLogicalServer(opRev, op, serverRev, server)
	if err == nil && op.OperationID == resumedBackupID && op.Status == protocolstate.OperationSucceeded {
		s.retry = func() error {
			_, _, err := s.BoltStore.UpdateOperationAndLogicalServer(opRev, op, serverRev, server)
			return err
		}
	}
	return saved, updated, err
}

func TestServerBackupRejectsLatePublicationAcrossGenerations(t *testing.T) {
	f := newResumedBackupFixture(t, true)
	writes := &backupPublicationStore{BoltStore: f.durable}
	f.engine.store = writes
	first := f.run(t)
	if first.Status != protocolstate.OperationSucceeded || writes.retry == nil {
		t.Fatalf("missing successful first publication: %s %s", first.Status, first.Error)
	}
	generation := backupNextGenerationID(resumedBackupID, backupEngineGeneration)
	if ready := f.server(t); ready.LifecycleState != protocolstate.ServerReady || ready.DataGenerationID != generation {
		t.Fatal("first backup did not resume into the next generation")
	}

	f.accept(t, followUpBackupID, false, 84)
	writes.requireStaleWriteRefused(t)
	lock, err := f.durable.GetResourceLock(store.LogicalServerLockScope(startTestEnvID, startTestServerID))
	if err != nil || lock.OperationID != followUpBackupID {
		t.Fatalf("late write displaced the new backup lock: %+v, %v", lock, err)
	}
	second := f.run(t)
	if second.Status != protocolstate.OperationSucceeded || stepFieldString(stepField(second.Result, "operation_data"), "data_generation_id") != generation {
		t.Fatalf("second backup did not publish the current generation: %s %s", second.Status, second.Error)
	}
	writes.requireStaleWriteRefused(t)
	f.requireCurrentBackupForDestroy(t)
}

func (f resumedBackupFixture) requireCurrentBackupForDestroy(t *testing.T) {
	t.Helper()
	if _, err := f.durable.GetResourceLock(store.LogicalServerLockScope(startTestEnvID, startTestServerID)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("lock after publication = %v, want released", err)
	}
	if err := f.planDestroy(t, resumedBackupID); err == nil || err.Error() != staleDestroyBackupError {
		t.Fatalf("destroy plan with older backup = %v, want %s", err, staleDestroyBackupError)
	}
	if err := f.planDestroy(t, followUpBackupID); err != nil {
		t.Fatalf("current backup no longer qualifies for a destroy plan: %v", err)
	}
}

func (s *backupPublicationStore) requireStaleWriteRefused(t *testing.T) {
	t.Helper()
	before := s.snapshot(t)
	if err := s.retry(); !errors.Is(err, store.ErrRevisionConflict) {
		t.Fatalf("delayed backup publication = %v, want %v", err, store.ErrRevisionConflict)
	}
	if !reflect.DeepEqual(s.snapshot(t), before) {
		t.Fatal("refused publication changed a backup, the logical server or their revisions")
	}
}

type backupPublicationSnapshot struct {
	server       store.StoredLogicalServer
	older, newer store.StoredOperation
}

func (s *backupPublicationStore) snapshot(t *testing.T) backupPublicationSnapshot {
	t.Helper()
	server, err := s.GetLogicalServer(startTestEnvID, startTestServerID)
	if err != nil {
		t.Fatal(err)
	}
	older, err := s.GetOperation(resumedBackupID)
	if err != nil {
		t.Fatal(err)
	}
	newer, err := s.GetOperation(followUpBackupID)
	if err != nil {
		t.Fatal(err)
	}
	return backupPublicationSnapshot{server, older, newer}
}
