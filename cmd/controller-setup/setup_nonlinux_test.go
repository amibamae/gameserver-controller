//go:build !linux

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestNonLinuxSetupRefusesLinuxMutations(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "missing")
	for _, action := range []string{"apply", "keys", "approvals", "recovery", "credentials", "ssh-key"} {
		t.Run(action, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			err := dispatch([]string{action, path}, &stdout, &stderr)
			if err == nil || err.Error() != "controller-setup mutations require a Linux host; plan remains available" {
				t.Fatalf("dispatch %s: %v", action, err)
			}
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unsupported setup command touched %s: %v", path, err)
			}
		})
	}
}
