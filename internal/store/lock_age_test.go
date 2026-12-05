package store

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

// Requirement L75: restart preserves non-terminal operations and their
// locks, and elapsed time alone never releases a lock. The store has no
// injectable clock, so the test ages the stored lock itself: it rewrites the
// lock's acquisition time to ten years ago, as if the controller had been
// down that long, and restarts.
const lockAge = 10 * 365 * 24 * time.Hour

func ageResourceLock(t *testing.T, path, scope string) time.Time {
	t.Helper()
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	aged := time.Now().UTC().Add(-lockAge).Truncate(time.Second)
	err = db.Update(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(locksBucket)
		lock, err := decodeResourceLock(bucket.Get([]byte(scope)))
		if err != nil {
			return err
		}
		lock.AcquiredAt = aged
		encoded, err := json.Marshal(lock)
		if err != nil {
			return err
		}
		return bucket.Put([]byte(scope), encoded)
	})
	if closeErr := db.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	return aged
}

func TestAgedLockIsNotReleasedByElapsedTime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "controller.db")
	accepted, scope := acceptBackupBeforeCrash(t, path)
	aged := ageResourceLock(t, path, scope)
	after := reopenAfterCrash(t, path)

	lock, err := after.GetResourceLock(scope)
	if err != nil {
		t.Fatal(err)
	}
	if lock.OperationID != accepted.Record.OperationID || !lock.AcquiredAt.Equal(aged) {
		t.Fatalf("aged lock = %q acquired %s, want %q acquired %s", lock.OperationID, lock.AcquiredAt, accepted.Record.OperationID, aged)
	}

	contender, _ := serverBackupRecord("after-ten-years")
	contender.IdempotencyKey = "after-ten-years-key"
	_, _, err = after.AcceptOperation(contender, proofOf("v1", verifier("v1", 3, 4)), []string{scope})
	if !errors.Is(err, ErrResourceConflict) {
		t.Fatalf("accept against a ten-year-old lock = %v, want %v", err, ErrResourceConflict)
	}
	if _, err := after.GetOperation("after-ten-years"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("refused contender was stored: %v", err)
	}

	still, err := after.GetResourceLock(scope)
	if err != nil || still != lock {
		t.Fatalf("lock after refused contender = %+v, %v; want unchanged %+v", still, err, lock)
	}
	recoverable, err := after.ListRecoverableOperations()
	if err != nil || len(recoverable) != 1 || recoverable[0].Record.OperationID != accepted.Record.OperationID {
		t.Fatalf("recoverable after ten years = %d, %v; want only %q", len(recoverable), err, accepted.Record.OperationID)
	}
}
