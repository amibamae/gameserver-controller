//go:build !windows

package config

import (
	"os"
	"testing"
)

func setAdapterFixtureAccess(t *testing.T, path string, writableByOthers bool) {
	t.Helper()
	mode := os.FileMode(0o600)
	if writableByOthers {
		mode = 0o660
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}
