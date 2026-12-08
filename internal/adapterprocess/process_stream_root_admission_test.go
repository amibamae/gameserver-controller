package adapterprocess

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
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
			assertEmptyStreamRoot(t, root)
		})
	}
}

const rejectLocalStreamInitializationEnv = "GSC_TEST_REJECT_LOCAL_STREAM_INITIALIZATION"

func TestStartRemovesLocalStreamAfterHandshakeRefusal(t *testing.T) {
	requireLinuxLocalStreams(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := privateStreamTestRoot(t)
	process, err := Start(t.Context(), loadSchemas(t), Config{
		Path:              executable,
		Args:              []string{"-test.run=^TestHelperRejectLocalStreamInitialization$"},
		Env:               []string{rejectLocalStreamInitializationEnv + "=1"},
		ControllerID:      "test.controller",
		ControllerVersion: "1",
		StreamSocketRoot:  root,
	})
	if process != nil {
		if closeErr := process.Close(); closeErr != nil {
			t.Error(closeErr)
		}
		t.Fatal("Start returned an adapter despite the rejected handshake")
	}
	var reply *rpcError
	if !errors.As(err, &reply) || reply.Code != codeServerError || reply.Message != "no mutually supported protocol version" {
		t.Fatalf("Start returned %v, want a protocol negotiation refusal", err)
	}
	assertEmptyStreamRoot(t, root)
}

func TestHelperRejectLocalStreamInitialization(t *testing.T) {
	if os.Getenv(rejectLocalStreamInitializationEnv) == "" {
		return
	}
	impl := fakeadapter.New(fakeDescriptor("0.0.1-draft"))
	if err := Serve(t.Context(), impl, os.Stdin, os.Stdout, ServeOptions{Schemas: loadSchemas(t)}); err != nil {
		t.Fatal(err)
	}
	os.Exit(0)
}

func assertEmptyStreamRoot(t *testing.T, root string) {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("stream root still has %d entries after startup failed", len(entries))
	}
}
