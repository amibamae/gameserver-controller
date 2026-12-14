package controllersetup

import (
	"runtime"
	"testing"
)

func requireLinuxSetupFilesystem(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("Debian installer integration requires Linux ownership, permissions, and systemd paths")
	}
}
