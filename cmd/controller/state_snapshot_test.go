package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// snapshotCommandFixture returns a configuration whose state store holds one
// unfinished operation, and that store's path.
func snapshotCommandFixture(t *testing.T) (configPath, statePath string) {
	t.Helper()
	statePath, _ = statusFixture(t)
	return writeSnapshotConfig(t, statePath), statePath
}

// writeSnapshotConfig writes a configuration next to the state database that
// names it, because the snapshot command reads the path from the file.
func writeSnapshotConfig(t *testing.T, statePath string) string {
	t.Helper()
	example, err := os.ReadFile(filepath.Join("..", "..", "configs", "controller.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	const examplePath = "path: ./var/controller.db"
	if !bytes.Contains(example, []byte(examplePath)) {
		t.Fatalf("example configuration no longer has %q", examplePath)
	}
	// The path is relative, so it must resolve from the configuration.
	configPath := filepath.Join(filepath.Dir(statePath), "controller.yaml")
	text := strings.Replace(string(example), examplePath, "path: ./"+filepath.Base(statePath), 1)
	if err := os.WriteFile(configPath, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return configPath
}

func runSnapshotCommand(args ...string) (stateSnapshotManifest, error) {
	var out bytes.Buffer
	if err := run(context.Background(), args, &out, io.Discard); err != nil {
		if out.Len() != 0 {
			return stateSnapshotManifest{}, errors.Join(err, errors.New("a failed command printed "+out.String()))
		}
		return stateSnapshotManifest{}, err
	}
	var manifest stateSnapshotManifest
	return manifest, json.Unmarshal(out.Bytes(), &manifest)
}

func takenSnapshot(t *testing.T) (path string, manifest stateSnapshotManifest) {
	t.Helper()
	configPath, _ := snapshotCommandFixture(t)
	path = filepath.Join(t.TempDir(), "state.snapshot")
	manifest, err := runSnapshotCommand("state-snapshot", "--config", configPath, "--output", path)
	if err != nil {
		t.Fatal(err)
	}
	return path, manifest
}

func requireFiles(t *testing.T, directory string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, entry := range entries {
		got = append(got, entry.Name())
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("files = %q, want %q", got, want)
	}
}

func TestStateSnapshotCanBeVerifiedAndRestored(t *testing.T) {
	configPath, _ := snapshotCommandFixture(t)
	path := filepath.Join(t.TempDir(), "state.snapshot")
	taken, err := runSnapshotCommand("state-snapshot", "--config", configPath, "--output", path)
	if err != nil {
		t.Fatal(err)
	}
	configDigest, _ := digestOf(t, configPath)
	want := newStateSnapshotManifest(configDigest, debug.ReadBuildInfo)
	want.CreatedAt = taken.CreatedAt
	want.SHA256, want.SizeBytes = digestOf(t, path)
	want.SnapshotContents = store.SnapshotContents{SchemaVersion: "5", Operations: 1, UnfinishedOperations: 1}
	if taken != want || taken.CreatedAt.IsZero() {
		t.Fatalf("manifest = %+v, want %+v", taken, want)
	}
	if verified, err := runSnapshotCommand("state-verify", "--snapshot", path); err != nil || verified != taken {
		t.Fatalf("verified manifest = %+v, %v, want %+v", verified, err, taken)
	}
	requireFiles(t, filepath.Dir(path), "state.snapshot", "state.snapshot.json")
	requirePrivateFiles(t, path, path+".json")
	requireRestorable(t, path)
}

func digestOf(t *testing.T, path string) (string, int64) {
	t.Helper()
	digest, size, err := fileDigest(path)
	if err != nil {
		t.Fatal(err)
	}
	return digest, size
}

// requireRestorable opens the snapshot as a controller would and requires its
// unfinished operation.
func requireRestorable(t *testing.T, path string) {
	t.Helper()
	restored, err := store.OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	pending, err := restored.ListRecoverableOperations()
	if err != nil || len(pending) != 1 || pending[0].Record.OperationID != "op-42" {
		t.Fatalf("unfinished operations of the restored store = %+v, %v", pending, err)
	}
}

func requirePrivateFiles(t *testing.T, paths ...string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return // Windows does not report Unix permission bits.
	}
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode = %v, %v, want 0600", path, info, err)
		}
	}
}

func TestStateSnapshotRefusesARunningController(t *testing.T) {
	configPath, statePath := snapshotCommandFixture(t)
	running, err := store.OpenBolt(statePath)
	if err != nil {
		t.Fatal(err)
	}
	defer running.Close()
	output := filepath.Join(t.TempDir(), "state.snapshot")
	if _, err := runSnapshotCommand("state-snapshot", "--config", configPath, "--output", output); !errors.Is(err, store.ErrStoreInUse) {
		t.Fatalf("snapshot of a running controller = %v, want %v", err, store.ErrStoreInUse)
	}
	requireFiles(t, filepath.Dir(output))
}

func TestStateSnapshotNeverReplacesAFile(t *testing.T) {
	configPath, _ := snapshotCommandFixture(t)
	for _, existing := range []string{"state.snapshot", "state.snapshot.json"} {
		t.Run(existing, func(t *testing.T) {
			directory := t.TempDir()
			if err := os.WriteFile(filepath.Join(directory, existing), []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := runSnapshotCommand("state-snapshot", "--config", configPath, "--output", filepath.Join(directory, "state.snapshot"))
			if !errors.Is(err, os.ErrExist) {
				t.Fatalf("snapshot over %s = %v, want %v", existing, err, os.ErrExist)
			}
			requireFiles(t, directory, existing)
			if content, err := os.ReadFile(filepath.Join(directory, existing)); err != nil || string(content) != "keep" {
				t.Fatalf("existing file = %q, %v, want it unchanged", content, err)
			}
		})
	}
}

func TestStateSnapshotOfADamagedStoreLeavesNoFile(t *testing.T) {
	configPath, statePath := snapshotCommandFixture(t)
	content, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	clear(content[2*os.Getpagesize():])
	if err := os.WriteFile(statePath, content, 0o600); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "state.snapshot")
	_, err = runSnapshotCommand("state-snapshot", "--config", configPath, "--output", output)
	if !errors.Is(err, store.ErrCorruptStore) || !strings.HasPrefix(err.Error(), "check state snapshot: ") {
		t.Fatalf("snapshot of a damaged store = %v, want %v", err, store.ErrCorruptStore)
	}
	requireFiles(t, filepath.Dir(output))
}

// editManifest rewrites one text in the manifest of the snapshot at path.
func editManifest(t *testing.T, path, old, replacement string) {
	t.Helper()
	content, err := os.ReadFile(path + ".json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(content, []byte(old)) {
		t.Fatalf("manifest %s has no %q", content, old)
	}
	if err := os.WriteFile(path+".json", bytes.Replace(content, []byte(old), []byte(replacement), 1), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestStateVerifyDetectsChanges(t *testing.T) {
	const mismatch = "state snapshot does not match its manifest checksum and size"
	for _, test := range []struct {
		name   string
		change func(*testing.T, string)
		want   string
	}{
		{"one changed byte", func(t *testing.T, path string) {
			content, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			content[len(content)-1] ^= 1
			if err := os.WriteFile(path, content, 0o600); err != nil {
				t.Fatal(err)
			}
		}, mismatch},
		{"truncated", func(t *testing.T, path string) {
			if err := os.Truncate(path, 4096); err != nil {
				t.Fatal(err)
			}
		}, mismatch},
		{"another size", func(t *testing.T, path string) { editManifest(t, path, `"size_bytes": `, `"size_bytes": 1`) }, mismatch},
		{"another operation count", func(t *testing.T, path string) { editManifest(t, path, `"operations": 1`, `"operations": 2`) }, "state snapshot contents do not match its manifest"},
		{"another format", func(t *testing.T, path string) { editManifest(t, path, "snapshot/v1", "snapshot/v2") }, `unsupported state snapshot format "gsc-controller-state-snapshot/v2"`},
		{"oversized manifest", func(t *testing.T, path string) {
			editManifest(t, path, "{", "{"+strings.Repeat(" ", maxStateSnapshotManifest))
		}, "state snapshot manifest is too large"},
		{"text far after the manifest", func(t *testing.T, path string) {
			editManifest(t, path, "\n}\n", "\n}\n"+strings.Repeat(" ", maxStateSnapshotManifest)+"{}")
		}, "state snapshot manifest is too large"},
		{"truncated manifest", func(t *testing.T, path string) { editManifest(t, path, "\n}\n", "") }, "decode state snapshot manifest: unexpected EOF"},
		{"text after the manifest", func(t *testing.T, path string) { editManifest(t, path, "\n}\n", "\n}\n{}") }, "state snapshot manifest has data after its end"},
		{"unknown field", func(t *testing.T, path string) { editManifest(t, path, `"format"`, `"extra": 1, "format"`) }, `decode state snapshot manifest: json: unknown field "extra"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			path, _ := takenSnapshot(t)
			test.change(t, path)
			if _, err := runSnapshotCommand("state-verify", "--snapshot", path); err == nil || err.Error() != test.want {
				t.Fatalf("verify = %v, want %q", err, test.want)
			}
		})
	}
}

func TestStateVerifyNeedsBothFiles(t *testing.T) {
	for _, missing := range []string{"", ".json"} {
		path, _ := takenSnapshot(t)
		if err := os.Remove(path + missing); err != nil {
			t.Fatal(err)
		}
		if _, err := runSnapshotCommand("state-verify", "--snapshot", path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("verify without %q = %v, want %v", path+missing, err, os.ErrNotExist)
		}
	}
}

func TestStateSnapshotCommandArguments(t *testing.T) {
	const (
		snapshotUsage = "state-snapshot requires --config PATH and --output FILE and accepts no positional arguments"
		verifyUsage   = "state-verify requires --snapshot FILE and accepts no positional arguments"
	)
	for _, test := range []struct{ args, want string }{
		{"state-snapshot", snapshotUsage},
		{"state-snapshot --config c.yaml", snapshotUsage},
		{"state-snapshot --output o", snapshotUsage},
		{"state-snapshot --config c.yaml --output o extra", snapshotUsage},
		{"state-snapshot --nope", "flag provided but not defined: -nope"},
		{"state-snapshot --help", ""},
		{"state-verify", verifyUsage},
		{"state-verify --snapshot s extra", verifyUsage},
		{"state-verify --nope", "flag provided but not defined: -nope"},
		{"state-verify --help", ""},
	} {
		err := run(context.Background(), strings.Fields(test.args), io.Discard, io.Discard)
		if got := errorText(err); got != test.want {
			t.Errorf("%s = %q, want %q", test.args, got, test.want)
		}
	}
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestStateSnapshotManifestWithoutBuildInfo(t *testing.T) {
	manifest := newStateSnapshotManifest("digest", func() (*debug.BuildInfo, bool) { return nil, false })
	if manifest.ControllerRevision != "unknown" || manifest.ControllerModified != "unknown" {
		t.Fatalf("manifest without build information = %+v", manifest)
	}
}

func TestStateSnapshotNeedsAConfigurationAndAStore(t *testing.T) {
	configPath, statePath := snapshotCommandFixture(t)
	output := filepath.Join(t.TempDir(), "state.snapshot")
	if _, err := runSnapshotCommand("state-snapshot", "--config", configPath+".missing", "--output", output); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("snapshot without a configuration = %v, want %v", err, os.ErrNotExist)
	}
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	if _, err := runSnapshotCommand("state-snapshot", "--config", configPath, "--output", output); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("snapshot without a store = %v, want %v", err, os.ErrNotExist)
	}
	requireFiles(t, filepath.Dir(output))
	if _, err := os.Stat(statePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused snapshot created the store: %v", err)
	}
}
