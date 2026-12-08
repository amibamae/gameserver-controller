package adapterprocess

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestStartLocalStreamRootAndLaunchFailure(t *testing.T) {
	requireLinuxLocalStreams(t)

	tests := []struct {
		name string
		mode os.FileMode
		want error
	}{
		{name: "non-private root refused before launch", mode: 0o750, want: errControllerLocalStreamUnavailable},
		{name: "private root cleaned after launch failure", mode: 0o700, want: os.ErrNotExist},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := privateStreamTestRoot(t)
			if err := os.Chmod(root, test.mode); err != nil {
				t.Fatal(err)
			}
			process, err := Start(t.Context(), loadSchemas(t), Config{
				Path:              filepath.Join(root, "missing-adapter"),
				ControllerID:      "test.controller",
				ControllerVersion: "1",
				StreamSocketRoot:  root,
			})
			if process != nil {
				if closeErr := process.Close(); closeErr != nil {
					t.Error(closeErr)
				}
				t.Fatal("Start returned an adapter despite the missing executable")
			}
			if !errors.Is(err, test.want) {
				t.Fatalf("Start returned %v, want %v", err, test.want)
			}
			entries, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("stream root still has %d entries after startup failed", len(entries))
			}
		})
	}
}
