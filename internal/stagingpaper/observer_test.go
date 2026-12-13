package stagingpaper

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestObserverMeasuresOnlyPinnedArtifacts(t *testing.T) {
	root := t.TempDir()
	writeArtifact(t, root, "paper.jar", "paper bytes")
	writeArtifact(t, root, "plugins/example.jar", "plugin bytes")
	writeArtifact(t, root, "world/fixture.dat", "world fixture")
	cfg := fixtureConfig(root)
	cfg.Artifacts = append(cfg.Artifacts, Artifact{ID: "plugin", Path: "plugins/example.jar", SHA256: fixtureDigest("expected plugin")})

	observer := newFixtureObserver(t, cfg)
	cfg.Artifacts[0].Path = "world/fixture.dat"
	cfg.Artifacts[0].ID = "world"
	result, err := observer.Observe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"paper": fixtureDigest("paper bytes"), "plugin": fixtureDigest("plugin bytes")}
	if !reflect.DeepEqual(result, want) {
		t.Fatalf("got %#v, want %#v", result, want)
	}
}

func TestNewRejectsInvalidRootAndArtifactCount(t *testing.T) {
	root := t.TempDir()
	tests := []struct {
		name    string
		change  func(*Config)
		wantErr string
	}{
		{"relative root", func(c *Config) { c.Root = "relative" }, "Paper artifact root must be a clean absolute path below the filesystem root"},
		{"filesystem root", func(c *Config) { c.Root = filepath.VolumeName(root) + string(filepath.Separator) }, "Paper artifact root must be a clean absolute path below the filesystem root"},
		{"unclean root", func(c *Config) { c.Root += string(filepath.Separator) + "." }, "Paper artifact root must be a clean absolute path below the filesystem root"},
		{"no artifacts", func(c *Config) { c.Artifacts = nil }, "Paper observer requires between 1 and 256 artifacts"},
		{"too many artifacts", func(c *Config) { c.Artifacts = make([]Artifact, maxArtifacts+1) }, "Paper observer requires between 1 and 256 artifacts"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := fixtureConfig(root)
			test.change(&cfg)
			_, err := New(cfg)
			requireError(t, err, test.wantErr)
		})
	}
}

func TestNewRejectsInvalidArtifactPins(t *testing.T) {
	const invalidPath = "Paper artifact path must be a canonical relative file path"
	const invalidID = "Paper artifact ID is invalid"
	const invalidDigest = "Paper artifact SHA-256 pin is invalid"

	root := t.TempDir()
	tests := []struct {
		name    string
		change  func(*Artifact)
		wantErr string
	}{
		{"path escaping root", func(a *Artifact) { a.Path = "../paper.jar" }, invalidPath},
		{"path to root", func(a *Artifact) { a.Path = "." }, invalidPath},
		{"noncanonical path", func(a *Artifact) { a.Path = "jars/../paper.jar" }, invalidPath},
		{"absolute path", func(a *Artifact) { a.Path = "/paper.jar" }, invalidPath},
		{"Windows path separator", func(a *Artifact) { a.Path = "plugins\\paper.jar" }, invalidPath},
		{"Windows alternate stream", func(a *Artifact) { a.Path = "paper.jar:other" }, invalidPath},
		{"control in path", func(a *Artifact) { a.Path = "paper.jar\x00" }, invalidPath},
		{"empty ID", func(a *Artifact) { a.ID = "" }, invalidID},
		{"control in ID", func(a *Artifact) { a.ID = "pa\x00per" }, invalidID},
		{"oversize ID", func(a *Artifact) { a.ID = strings.Repeat("x", maxArtifactIDRunes+1) }, invalidID},
		{"short digest", func(a *Artifact) { a.SHA256 = "abc" }, invalidDigest},
		{"invalid hex digest", func(a *Artifact) { a.SHA256 = strings.Repeat("x", 64) }, invalidDigest},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := fixtureConfig(root)
			test.change(&cfg.Artifacts[0])
			_, err := New(cfg)
			requireError(t, err, test.wantErr)
		})
	}
}

func TestNewRejectsDuplicateIDsAndPaths(t *testing.T) {
	root := t.TempDir()
	duplicates := []Artifact{
		{ID: "paper", Path: "other.jar", SHA256: fixtureDigest("duplicate ID")},
		{ID: "other", Path: "paper.jar", SHA256: fixtureDigest("duplicate path")},
	}
	for _, artifact := range duplicates {
		cfg := fixtureConfig(root)
		cfg.Artifacts = append(cfg.Artifacts, artifact)
		_, err := New(cfg)
		requireError(t, err, "Paper artifact IDs and paths must be unique")
	}
}

func TestObserverReturnsNoPartialMeasurements(t *testing.T) {
	root := t.TempDir()
	writeArtifact(t, root, "paper.jar", "paper bytes")
	cfg := fixtureConfig(root)
	cfg.Artifacts = append(cfg.Artifacts, Artifact{ID: "missing", Path: "missing.jar", SHA256: fixtureDigest("missing")})
	observer := newFixtureObserver(t, cfg)
	result, err := observer.Observe(t.Context())
	requireError(t, err, errArtifactUnavailable.Error())
	if result != nil {
		t.Fatalf("returned partial measurements after error: %#v", result)
	}
}

func TestObserverRespectsCanceledContext(t *testing.T) {
	cfg := fixtureConfig(filepath.Join(t.TempDir(), "unavailable"))
	observer := newFixtureObserver(t, cfg)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	result, err := observer.Observe(ctx)
	if !errors.Is(err, context.Canceled) || result != nil {
		t.Fatalf("got %#v, %v; want cancellation without observations", result, err)
	}
}

func fixtureConfig(root string) Config {
	return Config{
		Root: root,
		Artifacts: []Artifact{
			{ID: "paper", Path: "paper.jar", SHA256: strings.ToUpper(fixtureDigest("expected paper"))},
		},
	}
}

func fixtureDigest(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

func writeArtifact(t *testing.T, root, path, data string) {
	t.Helper()
	fullPath := filepath.Join(root, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fullPath, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func newFixtureObserver(t *testing.T, cfg Config) *Observer {
	t.Helper()
	observer, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return observer
}

func requireError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || err.Error() != want {
		t.Fatalf("got %v, want %q", err, want)
	}
}
