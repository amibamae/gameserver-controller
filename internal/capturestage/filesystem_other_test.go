//go:build !windows

package capturestage

import (
	"os"
	"testing"
)

func sealedCaptureReadOnly(_ *os.File, info os.FileInfo) bool {
	return info.Mode().Perm() == 0400
}

func markCapturePathPublic(t *testing.T, path string) {
	t.Helper()
	if err := os.Chmod(path, 0755); err != nil {
		t.Fatal(err)
	}
}
