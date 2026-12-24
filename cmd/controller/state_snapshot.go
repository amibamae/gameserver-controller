package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"time"

	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const (
	stateSnapshotFormat         = "gsc-controller-state-snapshot/v1"
	stateSnapshotManifestSuffix = ".json"
	// maxStateSnapshotManifest is far above any manifest this command writes.
	maxStateSnapshotManifest = 64 << 10
)

// stateSnapshotManifest describes a snapshot. It is written last, so a
// snapshot without one is incomplete.
type stateSnapshotManifest struct {
	Format             string    `json:"format"`
	CreatedAt          time.Time `json:"created_at"`
	SHA256             string    `json:"sha256"`
	SizeBytes          int64     `json:"size_bytes"`
	ControllerIdentity string    `json:"controller_identity"`
	ControllerRevision string    `json:"controller_revision"`
	ControllerModified string    `json:"controller_modified"`
	ConfigSHA256       string    `json:"config_sha256"`
	store.SnapshotContents
}

func runStateCommand(args []string, stdout, stderr io.Writer) error {
	if args[0] == "state-verify" {
		return runStateVerify(args[1:], stdout, stderr)
	}
	return runStateSnapshot(args[1:], stdout, stderr)
}

// runStateSnapshot copies the state database of a stopped controller to a new
// file and writes its manifest next to it.
func runStateSnapshot(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("controller state-snapshot", flag.ContinueOnError)
	flags.SetOutput(stderr)
	configPath := flags.String("config", "", "configuration of the stopped controller")
	output := flags.String("output", "", "new snapshot file; its manifest is written to the same path with .json added")
	if err := flags.Parse(args); err != nil {
		return helpIsNoError(err)
	}
	if flags.NArg() != 0 || strings.TrimSpace(*configPath) == "" || strings.TrimSpace(*output) == "" {
		return errors.New("state-snapshot requires --config PATH and --output FILE and accepts no positional arguments")
	}
	value, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	configDigest, _, err := fileDigest(*configPath)
	if err != nil {
		return err
	}
	manifest := newStateSnapshotManifest(configDigest, debug.ReadBuildInfo)
	statePath := config.ResolveStateStorePath(*configPath, value.Controller.StateStore.Path)
	if err := takeStateSnapshot(statePath, *output, manifest); err != nil {
		return err
	}
	return reportStateSnapshot(*output, stdout)
}

// runStateVerify checks a snapshot against its manifest.
func runStateVerify(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("controller state-verify", flag.ContinueOnError)
	flags.SetOutput(stderr)
	snapshot := flags.String("snapshot", "", "snapshot file; its manifest is read from the same path with .json added")
	if err := flags.Parse(args); err != nil {
		return helpIsNoError(err)
	}
	if flags.NArg() != 0 || strings.TrimSpace(*snapshot) == "" {
		return errors.New("state-verify requires --snapshot FILE and accepts no positional arguments")
	}
	return reportStateSnapshot(*snapshot, stdout)
}

func helpIsNoError(err error) error {
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	return err
}

func newStateSnapshotManifest(configDigest string, buildInfo func() (*debug.BuildInfo, bool)) stateSnapshotManifest {
	manifest := stateSnapshotManifest{
		Format: stateSnapshotFormat, CreatedAt: time.Now().UTC(), ControllerIdentity: buildIdentity,
		ControllerRevision: unknownBuildValue, ControllerModified: unknownBuildValue, ConfigSHA256: configDigest,
	}
	if info, ok := buildInfo(); ok {
		manifest.ControllerRevision = valueOrUnknown(buildSetting(info, "vcs.revision"))
		manifest.ControllerModified = valueOrUnknown(buildSetting(info, "vcs.modified"))
	}
	return manifest
}

// takeStateSnapshot writes the snapshot, checks what was written, and then
// publishes the manifest. After a failure it removes only files it created.
func takeStateSnapshot(statePath, output string, manifest stateSnapshotManifest) (err error) {
	hash := sha256.New()
	if err := writeNewSyncedFile(output, func(file io.Writer) error {
		return store.WriteSnapshot(statePath, io.MultiWriter(file, hash))
	}); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(output))
		}
	}()
	if manifest.SnapshotContents, err = store.InspectSnapshot(output); err != nil {
		return fmt.Errorf("check state snapshot: %w", err)
	}
	info, err := os.Stat(output)
	if err != nil {
		return err
	}
	manifest.SHA256, manifest.SizeBytes = hex.EncodeToString(hash.Sum(nil)), info.Size()
	if err := writeNewSyncedFile(output+stateSnapshotManifestSuffix, func(file io.Writer) error {
		encoder := json.NewEncoder(file)
		encoder.SetIndent("", "  ")
		return encoder.Encode(manifest)
	}); err != nil {
		return err
	}
	return nil
}

// writeNewSyncedFile creates a private file, which must not exist, and makes
// its content and directory entry durable. A file it could not finish is
// removed.
func writeNewSyncedFile(path string, write func(io.Writer) error) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := errors.Join(write(file), file.Sync(), file.Close(), syncParentDirectory(path)); err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return nil
}

func syncParentDirectory(path string) error {
	if runtime.GOOS == "windows" {
		return nil // Windows cannot sync a directory handle.
	}
	directory, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}

// reportStateSnapshot verifies the snapshot from disk and prints its manifest.
func reportStateSnapshot(path string, stdout io.Writer) error {
	manifest, err := verifyStateSnapshot(path)
	if err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(manifest)
}

// verifyStateSnapshot compares the snapshot's bytes and contents with its
// manifest. The checksum is compared first, so changed bytes are never parsed.
func verifyStateSnapshot(path string) (stateSnapshotManifest, error) {

	manifest, err := readStateSnapshotManifest(path + stateSnapshotManifestSuffix)
	if err != nil {
		return stateSnapshotManifest{}, err
	}
	digest, size, err := fileDigest(path)
	if err != nil {
		return stateSnapshotManifest{}, err
	}
	if digest != manifest.SHA256 || size != manifest.SizeBytes {
		return stateSnapshotManifest{}, errors.New("state snapshot does not match its manifest checksum and size")
	}
	contents, err := store.InspectSnapshot(path)
	if err != nil {
		return stateSnapshotManifest{}, fmt.Errorf("check state snapshot: %w", err)
	}
	if contents != manifest.SnapshotContents {
		return stateSnapshotManifest{}, errors.New("state snapshot contents do not match its manifest")
	}
	return manifest, nil
}

func readStateSnapshotManifest(path string) (stateSnapshotManifest, error) {
	file, err := os.Open(path)
	if err != nil {
		return stateSnapshotManifest{}, fmt.Errorf("read state snapshot manifest: %w", err)
	}
	defer file.Close() // Only read, so a close error loses nothing.
	content, err := io.ReadAll(io.LimitReader(file, maxStateSnapshotManifest+1))
	if err != nil {
		return stateSnapshotManifest{}, fmt.Errorf("read state snapshot manifest: %w", err)
	}
	if len(content) > maxStateSnapshotManifest {
		return stateSnapshotManifest{}, errors.New("state snapshot manifest is too large")
	}
	return decodeStateSnapshotManifest(content)
}

func decodeStateSnapshotManifest(content []byte) (stateSnapshotManifest, error) {
	var manifest stateSnapshotManifest
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil {
		return stateSnapshotManifest{}, fmt.Errorf("decode state snapshot manifest: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return stateSnapshotManifest{}, errors.New("state snapshot manifest has data after its end")
	}
	if manifest.Format != stateSnapshotFormat {
		return stateSnapshotManifest{}, fmt.Errorf("unsupported state snapshot format %q", manifest.Format)
	}
	return manifest, nil
}

// fileDigest returns the SHA-256 and the size of the file at path.
func fileDigest(path string) (string, int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer file.Close() // Only read, so a close error loses nothing.
	hash := sha256.New()
	size, err := io.Copy(hash, file)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(hash.Sum(nil)), size, nil
}
