package controllerruntime

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"

	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/releasemanifest"
	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
)

// loadReleaseManifest reads and verifies the configured signed release
// manifest. It returns nil when no manifest is configured; a reference server
// that selects a game release then fails to load.
func loadReleaseManifest(settings config.ReleaseManifest, configPath string, schemas *schemaregistry.Registry) (*releasemanifest.Manifest, error) {
	if !settings.Configured() {
		return nil, nil
	}
	keys := make([]releasemanifest.TrustedKey, len(settings.TrustedKeys))
	for index, key := range settings.TrustedKeys {
		public, err := base64.StdEncoding.DecodeString(key.PublicKey)
		if err != nil {
			return nil, fmt.Errorf("controller.release_manifest.trusted_keys %q public_key is not base64", key.KeyID)
		}
		keys[index] = releasemanifest.TrustedKey{KeyID: key.KeyID, PublicKey: public}
	}
	data, err := os.ReadFile(settings.ResolvePath(configPath))
	if err != nil {
		return nil, fmt.Errorf("read controller.release_manifest: %w", err)
	}
	manifest, err := releasemanifest.Load(data, keys, schemas)
	if err != nil {
		return nil, fmt.Errorf("controller.release_manifest: %w", err)
	}
	return manifest, nil
}

// referenceReleaseDescription returns the signed release description that
// pins the artifacts of the selected game release.
func referenceReleaseDescription(manifest *releasemanifest.Manifest, gameAdapterID, releaseID string) ([]byte, error) {
	if manifest == nil {
		return nil, errors.New("game_release_id requires controller.release_manifest")
	}
	release, ok := manifest.Lookup(gameAdapterID, releaseID)
	if !ok {
		return nil, fmt.Errorf("game release %q for %s is not in the signed release manifest", releaseID, gameAdapterID)
	}
	return release.Description, nil
}

// VerifiedReleaseDescription looks up a signed release for offline checks
// without opening the store or starting any adapters.
func VerifiedReleaseDescription(settings config.ReleaseManifest, configPath, gameAdapterID, releaseID string) ([]byte, error) {
	if !settings.Configured() {
		return nil, errors.New("rehearsal release requires controller.release_manifest")
	}
	schemas, err := schemaregistry.Load()
	if err != nil {
		return nil, err
	}
	manifest, err := loadReleaseManifest(settings, configPath, schemas)
	if err != nil {
		return nil, errors.New("could not verify the configured signed release manifest")
	}
	description, err := referenceReleaseDescription(manifest, gameAdapterID, releaseID)
	if err != nil {
		return nil, errors.New("selected game adapter and release are absent from the signed manifest")
	}
	return description, nil
}
