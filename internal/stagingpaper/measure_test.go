package stagingpaper

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestObserverRejectsUnavailableRoot(t *testing.T) {
	directory := t.TempDir()
	writeArtifact(t, directory, "paper.jar", "jar fixture")
	for _, path := range []string{"paper.jar", "missing"} {
		observer := newFixtureObserver(t, fixtureConfig(filepath.Join(directory, path)))
		result, err := observer.Observe(t.Context())
		requireError(t, err, errRootUnavailable.Error())
		if result != nil {
			t.Fatalf("returned measurements for invalid root: %#v", result)
		}
	}
}

func TestObserverRejectsNonregularArtifact(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "paper.jar"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := newFixtureObserver(t, fixtureConfig(root)).Observe(t.Context())
	requireError(t, err, errArtifactUnavailable.Error())
}

func TestObserverRejectsFinalSymlink(t *testing.T) {
	root := t.TempDir()
	writeArtifact(t, root, "same-root.jar", "jar bytes")
	linkArtifact(t, "same-root.jar", filepath.Join(root, "paper.jar"))
	_, err := newFixtureObserver(t, fixtureConfig(root)).Observe(t.Context())
	requireError(t, err, errArtifactUnavailable.Error())
}

func TestObserverRejectsSymlinkEscapingRoot(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	writeArtifact(t, outside, "paper.jar", "outside fixture")
	linkArtifact(t, outside, filepath.Join(root, "plugins"))
	cfg := fixtureConfig(root)
	cfg.Artifacts[0].Path = "plugins/paper.jar"
	_, err := newFixtureObserver(t, cfg).Observe(t.Context())
	requireError(t, err, errArtifactUnavailable.Error())
}

func linkArtifact(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable in fixture directory: %v", err)
	}
}

func TestMeasureRejectsArtifactAboveRemainingBudget(t *testing.T) {
	rootPath := t.TempDir()
	writeArtifact(t, rootPath, "paper.jar", "12345")
	root := openFixtureRoot(t, rootPath)
	_, err := measureArtifact(t.Context(), root, "paper.jar", 4)
	requireError(t, err, errArtifactLimit.Error())
}

func TestRecheckRejectsFileChangedAfterMeasurement(t *testing.T) {
	rootPath := t.TempDir()
	writeArtifact(t, rootPath, "paper.jar", "original")
	root := openFixtureRoot(t, rootPath)
	measured, err := measureArtifact(t.Context(), root, "paper.jar", 1024)
	if err != nil {
		t.Fatal(err)
	}
	writeArtifact(t, rootPath, "paper.jar", "changed size")
	err = recheckMeasurements(t.Context(), root, rootPath, []artifactMeasurement{measured})
	requireError(t, err, errArtifactChanged.Error())
}

func TestObserverRootPathMustKeepItsIdentity(t *testing.T) {
	parent := t.TempDir()
	rootPath := filepath.Join(parent, "original")
	if err := os.Mkdir(rootPath, 0o700); err != nil {
		t.Fatal(err)
	}
	root := openFixtureRoot(t, rootPath)
	other := t.TempDir()
	err := verifyRootPath(root, other)
	requireError(t, err, errRootUnavailable.Error())
}

func TestDigestRejectsUnexpectedLength(t *testing.T) {
	rootPath := t.TempDir()
	writeArtifact(t, rootPath, "paper.jar", "12345")
	file, err := os.Open(filepath.Join(rootPath, "paper.jar"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	_, err = hashArtifact(t.Context(), file, 4)
	if !errors.Is(err, errArtifactChanged) {
		t.Fatalf("got %v, want %v", err, errArtifactChanged)
	}
}

func openFixtureRoot(t *testing.T, path string) *os.Root {
	t.Helper()
	root, err := openArtifactRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})
	return root
}
