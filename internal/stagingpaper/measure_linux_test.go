package stagingpaper

import (
	"errors"
	"path/filepath"
	"syscall"
	"testing"
)

func TestLinuxOpenArtifactNeverFollowsFinalSymlink(t *testing.T) {
	rootPath := t.TempDir()
	writeArtifact(t, rootPath, "same-root.jar", "jar bytes")
	linkArtifact(t, "same-root.jar", filepath.Join(rootPath, "paper.jar"))
	root := openFixtureRoot(t, rootPath)
	file, err := openArtifactFile(root, "paper.jar")
	if file != nil {
		file.Close()
		t.Fatal("opened a final symlink")
	}
	if !errors.Is(err, syscall.ELOOP) {
		t.Fatalf("got %v, want ELOOP", err)
	}
}

func TestLinuxObserverRejectsFIFO(t *testing.T) {
	rootPath := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(rootPath, "paper.jar"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := newFixtureObserver(t, fixtureConfig(rootPath)).Observe(t.Context())
	requireError(t, err, errArtifactUnavailable.Error())
}
