package controllersetup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// journalHost records each installer host operation as one line and fails
// the operations a test selects.
type journalHost struct {
	calls          []string
	accountCreated bool
	ensureErr      error
	removeErr      error
	ownershipErr   error
	reloadErr      error
	// reloadErrOnce fails only the first DaemonReload with reloadErr.
	reloadErrOnce bool
	// previousOwner is the "owner:group" Ownership reports.
	previousOwner string
	// failChown fails Chown for a path that contains it.
	failChown string
	// canceled counts operations that received a canceled context.
	canceled int
}

func (h *journalHost) record(ctx context.Context, call string) {
	h.calls = append(h.calls, call)
	if ctx.Err() != nil {
		h.canceled++
	}
}

func (h *journalHost) EnsureServiceAccount(ctx context.Context, name, _ string) (bool, error) {
	h.record(ctx, "ensure "+name)
	return h.accountCreated, h.ensureErr
}

func (h *journalHost) RemoveServiceAccount(ctx context.Context, name string) error {
	h.record(ctx, "remove account "+name)
	return h.removeErr
}

func (h *journalHost) Ownership(ctx context.Context, path string) (string, string, error) {
	h.record(ctx, "ownership "+filepath.Base(path))
	if h.ownershipErr != nil {
		return "", "", h.ownershipErr
	}
	owner, group, found := strings.Cut(h.previousOwner, ":")
	if !found {
		return "root", "root", nil
	}
	return owner, group, nil
}

func (h *journalHost) Chown(ctx context.Context, path, owner, group string) error {
	h.record(ctx, "chown "+filepath.Base(path)+" "+owner+":"+group)
	if h.failChown != "" && strings.Contains(path, h.failChown) {
		return errors.New("chown failed")
	}
	return nil
}

func (h *journalHost) DaemonReload(ctx context.Context) error {
	h.record(ctx, "reload")
	err := h.reloadErr
	if h.reloadErrOnce {
		h.reloadErr = nil
	}
	return err
}

func assertJournalCalls(t *testing.T, host *journalHost, want ...string) {
	t.Helper()
	if !reflect.DeepEqual(host.calls, want) {
		t.Fatalf("host calls = %q\nwant %q", host.calls, want)
	}
}

func assertJournalError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

func assertRemoved(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s survived the rollback: %v", path, err)
		}
	}
}

func mkdirForTest(t *testing.T, path string) string {
	t.Helper()
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeForTest(t *testing.T, path string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

var errApplyFailed = errors.New("install controller file failed")

func TestInstallJournalRollbackUndoesNewestFirst(t *testing.T) {
	dir := t.TempDir()
	parent := mkdirForTest(t, filepath.Join(dir, "etc"))
	file := writeForTest(t, filepath.Join(parent, "config.yaml"))
	host := &journalHost{previousOwner: "operator:staff"}
	journal := &installJournal{operations: host, accountCreated: true, reloaded: true}
	journal.createdDirectory(parent)
	if err := journal.chownExisting(context.Background(), dir, "root", "gameserver-controller"); err != nil {
		t.Fatal(err)
	}
	journal.createdFile(file)

	err := journal.rollback(context.Background(), errApplyFailed)
	if !errors.Is(err, errApplyFailed) {
		t.Fatalf("rollback = %v, want the apply failure unchanged", err)
	}
	assertRemoved(t, file, parent)
	base := filepath.Base(dir)
	assertJournalCalls(t, host,
		"ownership "+base,
		"chown "+base+" root:gameserver-controller",
		"chown "+base+" operator:staff",
		"reload",
		"remove account gameserver-controller",
	)
}

func TestInstallJournalKeepsMatchingOwnershipWithoutAnUndoStep(t *testing.T) {
	host := &journalHost{previousOwner: "root:root"}
	journal := &installJournal{operations: host}
	if err := journal.chownExisting(context.Background(), "/etc/x", "root", "root"); err != nil {
		t.Fatal(err)
	}
	if len(journal.steps) != 0 {
		t.Fatalf("steps = %+v, want none for unchanged ownership", journal.steps)
	}
	assertJournalError(t, journal.rollback(context.Background(), errApplyFailed), "install controller file failed")
	assertJournalCalls(t, host, "ownership x", "chown x root:root")
}

func TestInstallJournalChownExistingFailures(t *testing.T) {
	host := &journalHost{ownershipErr: errors.New("read installation path ownership")}
	journal := &installJournal{operations: host}
	assertJournalError(t, journal.chownExisting(context.Background(), "/etc/x", "root", "root"), "read installation path ownership")
	assertJournalCalls(t, host, "ownership x")

	// A failed chown still leaves the restore step, so the rollback puts
	// back whatever the chown may have changed.
	host = &journalHost{previousOwner: "operator:staff", failChown: "/etc/x"}
	journal = &installJournal{operations: host}
	assertJournalError(t, journal.chownExisting(context.Background(), "/etc/x", "root", "root"), "chown failed")
	want := []undoStep{{kind: undoOwnership, path: "/etc/x", owner: "operator", group: "staff"}}
	if !reflect.DeepEqual(journal.steps, want) {
		t.Fatalf("steps = %+v, want %+v", journal.steps, want)
	}
}

func TestInstallJournalRollbackReportsEveryChangeLeftBehind(t *testing.T) {
	dir := t.TempDir()
	grown := mkdirForTest(t, filepath.Join(dir, "grown"))
	writeForTest(t, filepath.Join(grown, "foreign"))
	notAFile := mkdirForTest(t, filepath.Join(dir, "not-a-file"))
	writeForTest(t, filepath.Join(notAFile, "content"))
	host := &journalHost{
		previousOwner: "operator:staff", failChown: "owned",
		reloadErr: errors.New("systemd unavailable"), removeErr: errors.New("userdel failed"),
	}
	journal := &installJournal{operations: host, accountCreated: true, reloaded: true}
	journal.createdDirectory(grown)
	journal.createdFile(notAFile)
	journal.steps = append(journal.steps, undoStep{kind: undoOwnership, path: filepath.Join(dir, "owned"), owner: "operator", group: "staff"})

	err := journal.rollback(context.Background(), errDaemonReload)
	assertJournalError(t, err, "systemd daemon reload failed; rollback incomplete: "+
		"restore ownership of "+filepath.Join(dir, "owned")+" failed; "+
		"remove installed file "+notAFile+" failed; "+
		"remove created directory "+grown+" failed; "+
		"reload systemd after removing installed files failed; "+
		"remove created service account gameserver-controller failed")
	// Content the apply did not create is never deleted.
	for _, path := range []string{filepath.Join(grown, "foreign"), filepath.Join(notAFile, "content")} {
		if _, statErr := os.Lstat(path); statErr != nil {
			t.Fatalf("rollback deleted %s: %v", path, statErr)
		}
	}
}

func TestInstallJournalRollbackMessages(t *testing.T) {
	tests := []struct {
		name  string
		cause error
		want  string
	}{
		{name: "daemon reload", cause: errDaemonReload, want: "systemd daemon reload failed; newly installed files were removed"},
		{name: "other failure", cause: errApplyFailed, want: "install controller file failed"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			journal := &installJournal{operations: &journalHost{}}
			assertJournalError(t, journal.rollback(context.Background(), test.cause), test.want)
		})
	}
}

func TestInstallJournalRollbackIgnoresAlreadyRemovedPaths(t *testing.T) {
	dir := t.TempDir()
	host := &journalHost{}
	journal := &installJournal{operations: host}
	journal.createdDirectory(filepath.Join(dir, "gone-directory"))
	journal.createdFile(filepath.Join(dir, "gone-file"))
	assertJournalError(t, journal.rollback(context.Background(), errApplyFailed), "install controller file failed")
	assertJournalCalls(t, host)
}

func TestInstallJournalRollbackRunsAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	host := &journalHost{}
	journal := &installJournal{operations: host, accountCreated: true, reloaded: true}
	journal.steps = append(journal.steps, undoStep{kind: undoOwnership, path: "/etc/x", owner: "operator", group: "staff"})
	assertJournalError(t, journal.rollback(ctx, errApplyFailed), "install controller file failed")
	assertJournalCalls(t, host, "chown x operator:staff", "reload", "remove account gameserver-controller")
	if host.canceled != 0 {
		t.Fatalf("%d rollback operations received the canceled context", host.canceled)
	}
}

func TestInstallJournalRemovesOnlyAnAccountItCreated(t *testing.T) {
	host := &journalHost{}
	journal := &installJournal{operations: host}
	assertJournalError(t, journal.rollback(context.Background(), errApplyFailed), "install controller file failed")
	assertJournalCalls(t, host)
}
