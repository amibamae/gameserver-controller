package coordination

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"runtime"
	"strings"
	"time"
)

// lockPoll is how often a waiting command retries the lock file.
const lockPoll = 20 * time.Millisecond

// lockCreator creates the lock file. goos selects the platform rules for
// which create failures mean "busy, retry"; tests replace both.
type lockCreator struct {
	goos   string
	create func(path string) (*os.File, error)
}

var defaultLockCreator = lockCreator{goos: runtime.GOOS, create: createLockFile}

func createLockFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
}

// acquireLock creates path exclusively, waiting up to timeout while another
// command holds it. A lock left behind by a crashed command is never broken
// automatically: the command fails closed and names the holder instead.
func acquireLock(path string, timeout time.Duration, now time.Time) (func() error, error) {
	return defaultLockCreator.acquire(path, timeout, now)
}

func (c lockCreator) acquire(path string, timeout time.Duration, now time.Time) (func() error, error) {
	deadline := time.Now().Add(timeout)
	for {
		f, err := c.create(path)
		if err == nil {
			return writeLockOwner(f, path, now)
		}
		if !c.lockBusy(err) {
			return nil, fmt.Errorf("create lock %s: %w", path, err)
		}
		if time.Now().After(deadline) {
			return nil, lockTimeoutError(path, timeout, err)
		}
		time.Sleep(lockPoll)
	}
}

// lockBusy reports whether a failed create means the lock may become free.
// An existing lock is busy everywhere. On Windows, a lock another command
// has just removed can still be pending deletion, and creating it then fails
// with ERROR_ACCESS_DENIED, which errors.Is matches as fs.ErrPermission.
func (c lockCreator) lockBusy(err error) bool {
	if errors.Is(err, fs.ErrExist) {
		return true
	}
	return c.goos == "windows" && errors.Is(err, fs.ErrPermission)
}

// lockTimeoutError names the holder of a lock that is still held, and keeps
// the create error when access was still denied: then no holder may exist and
// the lock directory itself may deny access.
func lockTimeoutError(path string, timeout time.Duration, err error) error {
	if errors.Is(err, fs.ErrExist) {
		return lockHeldError(path, timeout)
	}
	return fmt.Errorf("create lock %s: access still denied after %s: %w", path, timeout, err)
}

func writeLockOwner(f *os.File, path string, now time.Time) (func() error, error) {
	_, werr := fmt.Fprintf(f, "pid=%d acquired=%s\n", os.Getpid(), formatTime(now))
	cerr := f.Close()
	release := func() error {
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("remove lock %s: %w", path, err)
		}
		return nil
	}
	if err := errors.Join(werr, cerr); err != nil {
		return nil, errors.Join(fmt.Errorf("write lock %s: %w", path, err), release())
	}
	return release, nil
}

func lockHeldError(path string, timeout time.Duration) error {
	holder := "holder unknown"
	if data, err := os.ReadFile(path); err == nil {
		holder = strings.TrimSpace(string(data))
	}
	return fmt.Errorf("coordination lock %s is still held after %s (%s); if no coordination command is running, remove the lock file and retry", path, timeout, holder)
}
