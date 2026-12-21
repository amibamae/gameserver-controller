package controllerruntime

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const (
	paperSource   = "fixture-level.dat"
	paperStart    = "start-paper"
	paperReady    = "paper-readback"
	paperMaxLevel = 1 << 20
)

// Only the Paper case changes the test data. Keep the original small limits
// and synthetic payload for all the other reference adapters.
func (m ManagementReferenceFixture) PreparePaperWake(t *testing.T, ip string, level []byte) (*EnrolledWake, *Runtime) {
	t.Helper()
	if len(level) == 0 || len(level) > paperMaxLevel {
		t.Fatal("invalid Paper level size")
	}
	return m.prepareWake(t, ip, level)
}

func (e *EnrolledWake) usePaperLevel(t *testing.T, level []byte) {
	t.Helper()
	writeWakeFile(t, e.f.dir, paperSource, level)
	e.base = replaceReferenceConfig(t, e.base, "maximum_bytes: 64", fmt.Sprintf("maximum_bytes: %d", paperMaxLevel))
	e.base = replaceReferenceConfig(t, e.base, "max_staging_bytes: 4096", fmt.Sprintf("max_staging_bytes: %d", 2*paperMaxLevel))
}

func (p *referenceProvider) loadFixtureWorld() error {
	data, err := os.ReadFile(filepath.Join(p.directory, paperSource))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(data) == 0 || len(data) > paperMaxLevel {
		return errors.New("invalid Paper level size")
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

// Return only the game.restore output, never the seed or storage copy.
func (e *EnrolledWake) PaperStart(t *testing.T, expected []byte) []byte {
	t.Helper()
	if err := awaitPaperFile(e.f.dir, paperStart); err != nil {
		t.Fatal(err)
	}
	level, err := os.ReadFile(filepath.Join(e.f.dir, referenceRestoredWorldFile))
	if err != nil || !bytes.Equal(level, expected) {
		t.Fatal("restored level.dat differs from stopped Paper world")
	}
	return level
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
	level := bytes.Repeat([]byte{0x1f, 0x8b, 0, 0xff}, 4096)
	e.usePaperLevel(t, level)
	value := f.load(t, e.base)
	ref := value.Servers[0].Lifecycle.Reference
	if ref.CapacityLimit != 1 || ref.AllowDestroy || !ref.Restore.ProvisionFromBackup {
		t.Fatal("unsafe Paper wake configuration")
	}
	if err := p.loadFixtureWorld(); err != nil || !bytes.Equal([]byte(p.fixtureWorld()), level) {
		t.Fatalf("binary level.dat: %v", err)
	}
}

func TestPaperRejectsInvalidLevelSize(t *testing.T) {
	p := &referenceProvider{directory: t.TempDir()}
	for _, size := range []int{0, paperMaxLevel + 1} {
		writeWakeFile(t, p.directory, paperSource, make([]byte, size))
		if err := p.loadFixtureWorld(); err == nil || err.Error() != "invalid Paper level size" {
			t.Fatalf("size %d: %v", size, err)
		}
	}
}

func TestPaperStartRequiresRestoredLevel(t *testing.T) {
	p := &referenceProvider{directory: t.TempDir()}
	writeWakeFile(t, p.directory, paperSource, []byte("expected"))
	if err := p.loadFixtureWorld(); err != nil {
		t.Fatal(err)
	}
	writeWakeFile(t, p.directory, referenceVMReplaced, []byte(referenceReplacement))
	for _, wrong := range []string{"", referenceBackupWorld, "corrupt"} {
		writeWakeFile(t, p.directory, referenceRestoredWorldFile, []byte(wrong))
		if err := p.requireRestoredReplacement(); err == nil || err.Error() != "replacement VM started without the restored world" {
			t.Fatalf("wrong level: %v", err)
		}
		if referenceFileExists(p.directory, paperStart) {
			t.Fatal("started Paper with wrong level")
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
