// Package stagingpaper measures pinned Paper artifact files for staging.
package stagingpaper

import (
	"context"
	"encoding/hex"
	"errors"
	"io/fs"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxArtifacts       = 256
	maxArtifactBytes   = 512 << 20
	maxSurveyBytes     = 1 << 30
	maxArtifactPath    = 4096
	maxArtifactIDRunes = 160
	observeTimeout     = 10 * time.Second
)

// Artifact binds a signed-release artifact ID to a relative path and SHA-256 pin.
type Artifact struct {
	ID     string `json:"artifact_id"`
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// Config identifies the dedicated staging directory and its pinned artifacts.
type Config struct {
	Root      string     `json:"root"`
	Artifacts []Artifact `json:"artifacts"`
}

// Observer measures only the files selected during construction.
type Observer struct {
	root      string
	artifacts []artifactPath
}

type artifactPath struct {
	id   string
	path string
}

// New validates the configuration without reading the artifact files.
func New(config Config) (*Observer, error) {
	if !validRoot(config.Root) {
		return nil, errors.New("Paper artifact root must be a clean absolute path below the filesystem root")
	}
	if len(config.Artifacts) == 0 || len(config.Artifacts) > maxArtifacts {
		return nil, errors.New("Paper observer requires between 1 and 256 artifacts")
	}
	artifacts, err := validateArtifacts(config.Artifacts)
	if err != nil {
		return nil, err
	}
	return &Observer{root: config.Root, artifacts: artifacts}, nil
}

func validRoot(root string) bool {
	return len(root) <= maxArtifactPath && filepath.IsAbs(root) &&
		filepath.Clean(root) == root && filepath.Dir(root) != root
}

func validateArtifacts(input []Artifact) ([]artifactPath, error) {
	artifacts := make([]artifactPath, 0, len(input))
	ids := make(map[string]bool, len(input))
	paths := make(map[string]bool, len(input))
	for _, artifact := range input {
		item, err := validateArtifact(artifact)
		if err != nil {
			return nil, err
		}
		pathKey := item.path
		if runtime.GOOS == "windows" {
			pathKey = strings.ToUpper(pathKey)
		}
		if ids[item.id] || paths[pathKey] {
			return nil, errors.New("Paper artifact IDs and paths must be unique")
		}
		ids[item.id], paths[pathKey] = true, true
		artifacts = append(artifacts, item)
	}
	return artifacts, nil
}

func validateArtifact(artifact Artifact) (artifactPath, error) {
	if !validArtifactID(artifact.ID) {
		return artifactPath{}, errors.New("Paper artifact ID is invalid")
	}
	path, err := localArtifactPath(artifact.Path)
	if err != nil {
		return artifactPath{}, err
	}
	if !validSHA256(artifact.SHA256) {
		return artifactPath{}, errors.New("Paper artifact SHA-256 pin is invalid")
	}
	return artifactPath{id: artifact.ID, path: path}, nil
}

func validArtifactID(value string) bool {
	return value != "" && utf8.ValidString(value) && value == strings.TrimSpace(value) &&
		validArtifactIDContent(value)
}

func validArtifactIDContent(value string) bool {
	return utf8.RuneCountInString(value) <= maxArtifactIDRunes &&
		strings.IndexFunc(value, unicode.IsControl) < 0
}

func localArtifactPath(path string) (string, error) {
	const message = "Paper artifact path must be a canonical relative file path"
	if len(path) > maxArtifactPath || path == "." || strings.ContainsAny(path, "\\:\x00") ||
		!fs.ValidPath(path) {
		return "", errors.New(message)
	}
	local, err := filepath.Localize(path)
	if err != nil {
		return "", errors.New(message)
	}
	return local, nil
}

func validSHA256(value string) bool {
	if len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

// Observe returns freshly measured lowercase digests. The adapter compares
// these measurements to the configured pins and the controller's manifest.
func (observer *Observer) Observe(ctx context.Context) (map[string]string, error) {
	switch runtime.GOOS {
	case "linux", "darwin", "freebsd", "windows":
	default:
		return nil, errors.New("Paper artifact observation requires Linux, macOS, FreeBSD or Windows")
	}
	ctx, cancel := context.WithTimeout(ctx, observeTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return observer.measure(ctx)
}
