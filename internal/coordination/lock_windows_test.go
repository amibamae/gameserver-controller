//go:build windows

package coordination

import (
	"io/fs"
	"runtime"
	"syscall"
	"testing"
)

// TestLockBusyMatchesWindowsDeletePending pins that the errno Windows returns
// for a lock pending deletion is the one lockBusy retries.
func TestLockBusyMatchesWindowsDeletePending(t *testing.T) {
	err := &fs.PathError{Op: "open", Path: LockFile, Err: syscall.ERROR_ACCESS_DENIED}
	if !defaultLockCreator.lockBusy(err) {
		t.Fatalf("lockBusy(%v) on %s = false, want true", err, runtime.GOOS)
	}
}
