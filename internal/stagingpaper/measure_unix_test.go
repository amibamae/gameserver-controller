//go:build linux || darwin || freebsd

package stagingpaper

import (
	"errors"
	"path/filepath"
	"runtime"
	"testing"

	"golang.org/x/sys/unix"
)

func TestUnixOpenArtifactNeverFollowsFinalSymlink(t *testing.T) {
	rootPath := t.TempDir()
	writeArtifact(t, rootPath, "same-root.jar", "jar bytes")
	linkArtifact(t, "same-root.jar", filepath.Join(rootPath, "paper.jar"))
	root := openFixtureRoot(t, rootPath)
	file, err := openArtifactFile(root, "paper.jar")
	if file != nil {
		file.Close()
		t.Fatal("opened a final symlink")
	}
	want := unix.ELOOP
	if runtime.GOOS == "freebsd" {
		// FreeBSD distinguishes a final-component link from traversal loops.
		want = unix.EMLINK
	}
	if !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
}

func TestUnixObserverRejectsFIFO(t *testing.T) {
	rootPath := t.TempDir()
	if err := unix.Mkfifo(filepath.Join(rootPath, "paper.jar"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := newFixtureObserver(t, fixtureConfig(rootPath)).Observe(t.Context())
	requireError(t, err, errArtifactUnavailable.Error())
}
