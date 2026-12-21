package controllerruntime

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	paperSource     = "fixture-world.bin"
	paperStart      = "start-paper"
	paperReady      = "paper-readback"
	PaperWorldLimit = 32 << 20
)

func PaperWorldRoots() []string {
	return []string{"world", "world_nether", "world_the_end"}
}

// Only the Paper case changes the test data. Keep the original small limits
// and synthetic payload for all the other reference adapters.
func (m ManagementReferenceFixture) PreparePaperWake(t *testing.T, ip string, world []byte) (*EnrolledWake, *Runtime) {
	t.Helper()
	if len(world) == 0 || len(world) > PaperWorldLimit {
		t.Fatal("invalid Paper world size")
	}
	return m.prepareWake(t, ip, world)
}

func (e *EnrolledWake) usePaperWorld(t *testing.T, world []byte) {
	t.Helper()
	writeWakeFile(t, e.f.dir, paperSource, world)
	e.base = replaceReferenceConfig(t, e.base, "relative_paths: [world]", fmt.Sprintf("relative_paths: [%s]", strings.Join(PaperWorldRoots(), ", ")))
	e.base = replaceReferenceConfig(t, e.base, "maximum_bytes: 64", fmt.Sprintf("maximum_bytes: %d", PaperWorldLimit))
	e.base = replaceReferenceConfig(t, e.base, "max_staging_bytes: 4096", fmt.Sprintf("max_staging_bytes: %d", 2*PaperWorldLimit))
}

func (p *referenceProvider) loadFixtureWorld() error {
	data, err := os.ReadFile(filepath.Join(p.directory, paperSource))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(data) == 0 || len(data) > PaperWorldLimit {
		return errors.New("invalid Paper world size")
	}
	p.world = string(data)
	return nil
}

func (p *referenceProvider) fixtureWorld() string {
	if p.world == "" {
		return referenceBackupWorld
	}
	return p.world
}

// Called only after the replacement's execution.unit.start has verified the
// bytes. Do not report running until the parent queried the new Paper process.
func (p *referenceProvider) awaitPaperReadback() error {
	if p.world == "" {
		return nil
	}
	if err := referenceWriteJSON(filepath.Join(p.directory, paperStart), referenceReplacement); err != nil {
		return err
	}
	return awaitPaperFile(p.directory, paperReady)
}

func awaitPaperFile(dir, file string) error {
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if referenceFileExists(dir, file) {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return fmt.Errorf("timed out waiting for %s", file)
}

// Read the scripted storage copy into an independent Paper verifier before
// the test grants simulated retirement. The destination still uses game.restore.
func (e *EnrolledWake) StoredPaperWorld(expected []byte) ([]byte, error) {
	var ref referenceDocument
	if err := referenceReadJSON(filepath.Join(e.f.dir, referenceStoredRefFile), &ref); err != nil || ref["version_id"] != referenceBackupVersion {
		return nil, errors.New("unexpected stored Paper backup version")
	}
	data, err := os.ReadFile(filepath.Join(e.f.dir, referenceStoredObjectFile))
	if err != nil || !bytes.Equal(data, expected) {
		return nil, errors.New("stored Paper backup differs from stopped world")
	}
	return data, nil
}

func TestPaperStoredObjectIdentity(t *testing.T) {
	e := &EnrolledWake{}
	e.f.dir = t.TempDir()
	expected := []byte("stopped-world")
	for _, tc := range []struct{ version, body, want string }{
		{"wrong", "stopped-world", "unexpected stored Paper backup version"},
		{referenceBackupVersion, "changed-world", "stored Paper backup differs from stopped world"},
		{referenceBackupVersion, "stopped-world", ""},
	} {
		if err := referenceWriteJSON(filepath.Join(e.f.dir, referenceStoredRefFile), referenceDocument{"version_id": tc.version}); err != nil {
			t.Fatal(err)
		}
		writeWakeFile(t, e.f.dir, referenceStoredObjectFile, []byte(tc.body))
		data, err := e.StoredPaperWorld(expected)
		if tc.want == "" {
			if err != nil || !bytes.Equal(data, expected) {
				t.Fatalf("stored Paper world: %v", err)
			}
		} else if err == nil || err.Error() != tc.want || data != nil {
			t.Fatalf("got %v, want %q", err, tc.want)
		}
	}
}

// Return only the game.restore output, never the seed or storage copy.
func (e *EnrolledWake) PaperStart(t *testing.T, expected []byte) []byte {
	t.Helper()
	if err := awaitPaperFile(e.f.dir, paperStart); err != nil {
		t.Fatal(err)
	}
	world, err := os.ReadFile(filepath.Join(e.f.dir, referenceRestoredWorldFile))
	if err != nil || !bytes.Equal(world, expected) {
		t.Fatal("restored data differs from stopped Paper world")
	}
	return world
}

func (e *EnrolledWake) PaperReadback(t *testing.T) {
	t.Helper()
	writeWakeFile(t, e.f.dir, paperReady, []byte("verified"))
}

func TestPaperBackupFixture(t *testing.T) {
	f := prepareReferenceFixture(t)
	p := &referenceProvider{directory: f.dir}
	if err := p.loadFixtureWorld(); err != nil || p.fixtureWorld() != referenceBackupWorld {
		t.Fatalf("default reference payload: %v", err)
	}
	e := &EnrolledWake{f: f, base: stagingWakeText(t, f, f.dir)}
	world := bytes.Repeat([]byte{0x1f, 0x8b, 0, 0xff}, 4096)
	e.usePaperWorld(t, world)
	value := f.load(t, e.base)
	ref := value.Servers[0].Lifecycle.Reference
	if ref.CapacityLimit != 1 || ref.AllowDestroy || !ref.Restore.ProvisionFromBackup {
		t.Fatal("unsafe Paper wake configuration")
	}
	if paths := ref.Backup.DataSets[0].RelativePaths; !slices.Equal(paths, PaperWorldRoots()) {
		t.Fatalf("unexpected Paper backup roots: %v", paths)
	}
	if err := p.loadFixtureWorld(); err != nil || !bytes.Equal([]byte(p.fixtureWorld()), world) {
		t.Fatalf("binary world: %v", err)
	}
}

func TestPaperRejectsInvalidWorldSize(t *testing.T) {
	p := &referenceProvider{directory: t.TempDir()}
	for _, size := range []int{0, PaperWorldLimit + 1} {
		writeWakeFile(t, p.directory, paperSource, make([]byte, size))
		if err := p.loadFixtureWorld(); err == nil || err.Error() != "invalid Paper world size" {
			t.Fatalf("size %d: %v", size, err)
		}
	}
}

func TestPaperStartRequiresRestoredWorld(t *testing.T) {
	p := &referenceProvider{directory: t.TempDir()}
	writeWakeFile(t, p.directory, paperSource, []byte("expected"))
	if err := p.loadFixtureWorld(); err != nil {
		t.Fatal(err)
	}
	writeWakeFile(t, p.directory, referenceVMReplaced, []byte(referenceReplacement))
	for _, wrong := range []string{"", referenceBackupWorld, "corrupt"} {
		writeWakeFile(t, p.directory, referenceRestoredWorldFile, []byte(wrong))
		if err := p.requireRestoredReplacement(); err == nil || err.Error() != "replacement VM started without the restored world" {
			t.Fatalf("wrong world: %v", err)
		}
		if referenceFileExists(p.directory, paperStart) {
			t.Fatal("started Paper with wrong world")
		}
	}
	writeWakeFile(t, p.directory, referenceRestoredWorldFile, []byte("expected"))
	done := make(chan error, 1)
	go func() { done <- p.requireRestoredReplacement() }()
	e := &EnrolledWake{}
	e.f.dir = p.directory
	e.PaperStart(t, []byte("expected"))
	select {
	case <-done:
		t.Fatal("running before readback")
	default:
	}
	e.PaperReadback(t)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
