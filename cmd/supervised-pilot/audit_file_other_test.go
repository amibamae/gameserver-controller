//go:build !windows

package main

import (
	"os"
	"testing"
)

func assertPrivateAuditFile(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("audit file mode = %#o, want %#o", got, 0o600)
	}
}
