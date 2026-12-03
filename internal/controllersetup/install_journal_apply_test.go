//go:build !windows

package controllersetup

import (
	"context"
	"errors"
	"os"
	"testing"
)

// These tests apply setupR3Bundle to a temporary root and pin how a failed
// apply undoes every host change: created paths, the service account, and
// the ownership of paths that existed before.

func applyWithJournalHost(t *testing.T, root string, host *journalHost, want string) {
	t.Helper()
	assertJournalError(t, ApplyInstallBundle(context.Background(), root, debianHost, setupR3Bundle(), host), want)
}

func TestApplyRollbackRemovesTheCreatedServiceAccountLast(t *testing.T) {
	root := t.TempDir()
	host := &journalHost{accountCreated: true, failChown: "/usr/local/bin/.gsc-install-"}
	applyWithJournalHost(t, root, host, "install controller file failed")
	if last := host.calls[len(host.calls)-1]; last != "remove account gameserver-controller" {
		t.Fatalf("last host call = %q, want the account removal (all calls %q)", last, host.calls)
	}
	setupR3AssertDeepEqual(t, "root entries", setupR3Entries(t, root), []string{})
}

func TestApplyRollbackRemovesAnAccountCreatedBeforeEnsureFailed(t *testing.T) {
	root := t.TempDir()
	host := &journalHost{accountCreated: true, ensureErr: errors.New("useradd failed")}
	applyWithJournalHost(t, root, host, "create or validate controller service account failed")
	assertJournalCalls(t, host, "ensure gameserver-controller", "remove account gameserver-controller")
}

func TestApplyKeepsAnExistingServiceAccount(t *testing.T) {
	root := t.TempDir()
	host := &journalHost{reloadErr: errors.New("systemd unavailable"), reloadErrOnce: true}
	applyWithJournalHost(t, root, host, "systemd daemon reload failed; newly installed files were removed")
	for _, call := range host.calls {
		if call == "remove account gameserver-controller" {
			t.Fatalf("removed a service account this apply did not create: %q", host.calls)
		}
	}
	setupR3AssertDeepEqual(t, "root entries", setupR3Entries(t, root), []string{})
}

func TestApplyRollbackRestoresTheOwnershipOfAnExistingDirectory(t *testing.T) {
	root := t.TempDir()
	setupR3MakeDirectory(t, mapRootPath(root, "/var/lib/gsc"), 0o750)
	host := &journalHost{previousOwner: "operator:staff", reloadErr: errors.New("systemd unavailable"), reloadErrOnce: true}
	applyWithJournalHost(t, root, host, "systemd daemon reload failed; newly installed files were removed")
	setupR3MatchCalls(t, host.calls,
		"ensure gameserver-controller",
		"ownership gsc",
		"chown gsc gameserver-controller:gameserver-controller",
		`chown \.gsc-install-\d+ root:gameserver-controller`,
		`chown \.gsc-install-\d+ root:root`,
		"reload",
		"chown gsc operator:staff",
		"reload",
	)
	// The existing state directory and its parents stay; the files and
	// the directories created for them are removed.
	setupR3AssertDeepEqual(t, "root entries", setupR3Entries(t, root), []string{"var"})
	setupR3AssertDeepEqual(t, "/var/lib entries", setupR3Entries(t, mapRootPath(root, "/var/lib")), []string{"gsc"})
}

func TestApplyOwnershipReadFailures(t *testing.T) {
	tests := []struct {
		name     string
		existing string
		want     string
	}{
		{name: "existing directory", existing: "/var/lib/gsc", want: "set installation directory ownership failed"},
		{name: "existing file", existing: "/etc/gsc/config.yaml", want: "install controller file failed"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			bundle := setupR3Bundle()
			if test.existing == bundle.Directories[0].Path {
				setupR3MakeDirectory(t, mapRootPath(root, test.existing), bundle.Directories[0].Mode)
			} else {
				writeAt(t, root, bundle.Files[0].Path, bundle.Files[0].Mode, string(bundle.Files[0].Content))
			}
			before := setupR3Entries(t, root)
			host := &journalHost{ownershipErr: errors.New("read installation path ownership")}
			applyWithJournalHost(t, root, host, test.want)
			setupR3AssertDeepEqual(t, "root entries", setupR3Entries(t, root), before)
		})
	}
}

func TestApplyReportsAnIncompleteRollback(t *testing.T) {
	root := t.TempDir()
	host := &journalHost{accountCreated: true, reloadErr: errors.New("systemd unavailable"), removeErr: errors.New("userdel failed")}
	applyWithJournalHost(t, root, host, "systemd daemon reload failed; rollback incomplete: "+
		"reload systemd after removing installed files failed; remove created service account gameserver-controller failed")
}

func setupR3MakeDirectory(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(path, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}
