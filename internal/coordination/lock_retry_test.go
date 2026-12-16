package coordination

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// deniedCreator fails the first denials creates with an access-denied error,
// the way Windows fails to create a lock whose deletion is still pending,
// then creates the lock for real. It counts every attempt.
func deniedCreator(goos string, denials int, attempts *int) lockCreator {
	return lockCreator{goos: goos, create: func(path string) (*os.File, error) {
		*attempts++
		if *attempts <= denials {
			return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrPermission}
		}
		return createLockFile(path)
	}}
}

func TestLockRetriesDeletePendingOnWindows(t *testing.T) {
	path := filepath.Join(t.TempDir(), LockFile)
	attempts := 0
	release, err := deniedCreator("windows", 2, &attempts).acquire(path, 10*lockPoll, t0)
	if err != nil {
		t.Fatalf("acquire after a pending delete: %v", err)
	}
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3", attempts)
	}
	want := fmt.Sprintf("pid=%d acquired=%s\n", os.Getpid(), ts(0))
	if got := readFile(t, path); got != want {
		t.Fatalf("lock content = %q, want %q", got, want)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
}

func TestLockAccessDeniedFails(t *testing.T) {
	cases := []struct {
		name, goos   string
		wantAttempts int
		wantErr      string
	}{
		// Elsewhere access denied is never a lock that is going away.
		{"other platforms fail at once", "linux", 1, "create lock %[1]s: open %[1]s: permission denied"},
		// On Windows it is retried, but not past the lock timeout.
		{"windows fails after the timeout", "windows", -1, "create lock %[1]s: access still denied after 20ms: open %[1]s: permission denied"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), LockFile)
			attempts := 0
			_, err := deniedCreator(tc.goos, 1<<30, &attempts).acquire(path, lockPoll, t0)
			wantErr(t, err, fmt.Sprintf(tc.wantErr, path))
			if !errors.Is(err, fs.ErrPermission) {
				t.Fatalf("error %v does not wrap fs.ErrPermission", err)
			}
			assertAttempts(t, attempts, tc.wantAttempts)
			if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
				t.Fatalf("lock created after a denied create: %v", statErr)
			}
		})
	}
}

// assertAttempts checks an exact attempt count, or with want -1 that the
// create was retried at least once.
func assertAttempts(t *testing.T, got, want int) {
	t.Helper()
	if want < 0 && got < 2 {
		t.Fatalf("attempts = %d, want a retry", got)
	}
	if want >= 0 && got != want {
		t.Fatalf("attempts = %d, want %d", got, want)
	}
}

func TestLockBusy(t *testing.T) {
	exist := &fs.PathError{Op: "open", Path: "x", Err: fs.ErrExist}
	denied := &fs.PathError{Op: "open", Path: "x", Err: fs.ErrPermission}
	missing := &fs.PathError{Op: "open", Path: "x", Err: fs.ErrNotExist}
	cases := []struct {
		goos string
		err  error
		want bool
	}{
		{"linux", exist, true},
		{"windows", exist, true},
		{"linux", denied, false},
		{"darwin", denied, false},
		{"windows", denied, true},
		{"windows", missing, false},
	}
	for _, tc := range cases {
		if got := (lockCreator{goos: tc.goos}).lockBusy(tc.err); got != tc.want {
			t.Errorf("lockBusy(%s, %v) = %v, want %v", tc.goos, tc.err, got, tc.want)
		}
	}
}
