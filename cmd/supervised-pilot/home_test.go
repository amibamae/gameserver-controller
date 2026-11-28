package main

import (
	"path/filepath"
	"testing"
)

// isolateHome points the user's home directory at a fresh temporary
// directory for the rest of the test and returns it. It sets both HOME and
// USERPROFILE because os.UserHomeDir reads USERPROFILE on Windows; setting
// HOME alone lets tests write the audit log into the developer's real home.
func isolateHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	return home
}

func TestIsolateHomeKeepsAuditLogInsideTestDirectory(t *testing.T) {
	home := isolateHome(t)
	path, err := defaultAuditPath()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, ".local", "state", "gsc-pilot", "operations.jsonl")
	if path != want {
		t.Fatalf("audit path = %q, want %q", path, want)
	}
}
