// SPDX-License-Identifier: Apache-2.0

package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
)

// These tests close the store without finishing an accepted operation, as a
// controller crash would, and check what a restarted controller finds.

const crashLockContenders = 8

// acceptBackupBeforeCrash accepts a server.backup on a fresh store at path,
// closes the store and returns the stored operation and its lock scope.
func acceptBackupBeforeCrash(t *testing.T, path string) (StoredOperation, string) {
	t.Helper()
	before, err := OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	testLogicalServerFixture(t, before)
	record, scope := serverBackupRecord("crash-backup")
	accepted, replayed, err := before.AcceptOperation(record, proofOf("v1", verifier("v1", 1, 2)), []string{scope})
	if err != nil || replayed {
		t.Fatalf("accept before crash: replayed=%v err=%v", replayed, err)
	}
	if err := before.Close(); err != nil {
		t.Fatal(err)
	}
	return accepted, scope
}

func reopenAfterCrash(t *testing.T, path string) *BoltStore {
	t.Helper()
	after, err := OpenBolt(path)
	if err != nil {
		t.Fatalf("reopen after crash: %v", err)
	}
	t.Cleanup(func() {
		if err := after.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	return after
}

func TestCrashRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "controller.db")
	accepted, scope := acceptBackupBeforeCrash(t, path)
	after := reopenAfterCrash(t, path)

	recoverable, err := after.ListRecoverableOperations()
	if err != nil {
		t.Fatal(err)
	}
	if len(recoverable) != 1 || recoverable[0].Record.OperationID != accepted.Record.OperationID || recoverable[0].Revision != accepted.Revision {
		t.Fatalf("recoverable after restart = %#v, want only %q at revision %d", recoverable, accepted.Record.OperationID, accepted.Revision)
	}
	lock, err := after.GetResourceLock(scope)
	if err != nil {
		t.Fatal(err)
	}
	if lock.OperationID != accepted.Record.OperationID {
		t.Fatalf("lock %q after restart is owned by %q, want %q", scope, lock.OperationID, accepted.Record.OperationID)
	}
	if err := after.db.View(verifyRecoveryIndexes); err != nil {
		t.Fatalf("recovery indexes after restart: %v", err)
	}
}

func TestIdempotencyAfterCrash(t *testing.T) {
	path := filepath.Join(t.TempDir(), "controller.db")
	accepted, scope := acceptBackupBeforeCrash(t, path)
	after := reopenAfterCrash(t, path)

	retry, _ := serverBackupRecord("crash-backup-retry")
	replay, replayed, err := after.AcceptOperation(retry, proofOf("v1", verifier("v1", 1, 2)), []string{scope})
	if err != nil {
		t.Fatalf("retry after restart: %v", err)
	}
	if !replayed || replay.Record.OperationID != accepted.Record.OperationID {
		t.Fatalf("retry after restart: replayed=%v operation=%q, want replay of %q", replayed, replay.Record.OperationID, accepted.Record.OperationID)
	}
	if _, err := after.GetOperation(retry.OperationID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("replayed retry created operation %q: %v", retry.OperationID, err)
	}

	other, _ := serverBackupRecord("crash-backup-other")
	other.IdempotencyKey = "other-key"
	_, _, err = after.AcceptOperation(other, proofOf("v1", verifier("v1", 3, 4)), []string{scope})
	want := fmt.Sprintf("scope %q owned by operation %q", scope, accepted.Record.OperationID)
	requireRejected(t, err, ErrResourceConflict, want)
}

func TestConcurrentLockContentionStress(t *testing.T) {
	store := openTestStore(t)
	testLogicalServerFixture(t, store)
	errs := make([]error, crashLockContenders)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			record, scope := serverBackupRecord(fmt.Sprintf("contender-%d", i))
			record.IdempotencyKey = fmt.Sprintf("contender-key-%d", i)
			proof := proofOf("v1", verifier("v1", byte(i+1), byte(i+101)))
			_, _, errs[i] = store.AcceptOperation(record, proof, []string{scope})
		}(i)
	}
	wg.Wait()

	winner := contentionWinner(t, errs)
	_, scope := serverBackupRecord("")
	lock, err := store.GetResourceLock(scope)
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("contender-%d", winner); lock.OperationID != want {
		t.Fatalf("lock owner = %q, want winner %q", lock.OperationID, want)
	}
}

// contentionWinner requires exactly one nil error and a resource conflict for
// every other contender, and returns the winner's index.
func contentionWinner(t *testing.T, errs []error) int {
	t.Helper()
	winner := -1
	for i, err := range errs {
		if err == nil {
			if winner >= 0 {
				t.Fatalf("contenders %d and %d both acquired the server lock", winner, i)
			}
			winner = i
			continue
		}
		if !errors.Is(err, ErrResourceConflict) {
			t.Fatalf("contender %d: got %v, want ErrResourceConflict", i, err)
		}
	}
	if winner < 0 {
		t.Fatal("no contender acquired the server lock")
	}
	return winner
}
