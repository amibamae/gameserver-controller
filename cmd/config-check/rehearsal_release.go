package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"

	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/controllerruntime"
	"github.com/amibamae/gameserver-controller/internal/stagingpaper"
)

func checkRehearsalRelease(value config.Config, configPath, artifactID, localPath string) error {
	server, err := rehearsalServer(value)
	if err != nil {
		return err
	}
	ref := server.Lifecycle.Reference
	description, err := controllerruntime.VerifiedReleaseDescription(value.Controller.ReleaseManifest, configPath, server.Adapters.Game, ref.GameReleaseID)
	if err != nil {
		return err
	}
	pin, err := releaseArtifactDigest(description, ref, artifactID)
	if err != nil {
		return err
	}
	return verifyLocalArtifact(localPath, artifactID, pin)
}

// Require one signed entry to authorize the ID, URI and checksum together.
// The release schema requires SHA-256 and the loader rejects duplicate IDs.
func releaseArtifactDigest(description []byte, ref *config.ReferenceLifecycle, id string) (string, error) {
	var release struct {
		Artifacts []struct {
			ID       string `json:"artifact_id"`
			URI      string `json:"artifact_uri"`
			Checksum struct {
				Digest string `json:"digest"`
			} `json:"checksum"`
		} `json:"artifacts"`
	}
	if err := json.Unmarshal(description, &release); err != nil {
		return "", errors.New("cannot decode signed release artifacts")
	}
	digest, _ := ref.ArtifactChecksum["digest"].(string)
	for _, artifact := range release.Artifacts {
		if artifact.ID != id || artifact.URI != ref.ArtifactURI {
			continue
		}
		if len(ref.ArtifactChecksum) == 2 && ref.ArtifactChecksum["algorithm"] == "sha256" && strings.EqualFold(artifact.Checksum.Digest, digest) {
			return artifact.Checksum.Digest, nil
		}
	}
	return "", errors.New("configured artifact does not match the selected signed release artifact")
}

func verifyLocalArtifact(path, id, digest string) error {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return errors.New("cannot resolve local artifact path")
	}
	observer, err := stagingpaper.New(stagingpaper.Config{
		Root:      filepath.Dir(absolute),
		Artifacts: []stagingpaper.Artifact{{ID: id, Path: filepath.Base(absolute), SHA256: digest}},
	})
	if err != nil {
		return err
	}
	measured, err := observer.Observe(context.Background())
	if err != nil {
		return err
	}
	if !strings.EqualFold(measured[id], digest) {
		return errors.New("local artifact SHA-256 does not match the signed release")
	}
	return nil
}
