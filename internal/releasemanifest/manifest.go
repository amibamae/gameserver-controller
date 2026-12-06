package releasemanifest

import (
	"encoding/json"

	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
)

// Manifest is a release manifest whose signature verified under a trusted
// key and whose releases all passed schema and uniqueness checks.
type Manifest struct {
	signedBy string
	releases map[releaseKey]Release
}

// Load parses the envelope in data, verifies that a key in keys signed its
// manifest, and validates every release against the protocol schema in
// schemas. Errors wrap ErrInvalidTrustedKeys, ErrMissingSchemas,
// ErrInvalidManifest or ErrUntrusted. The signature is checked before any
// release content is examined.
func Load(data []byte, keys []TrustedKey, schemas *schemaregistry.Registry) (*Manifest, error) {
	trusted, err := trustedKeySet(keys)
	if err != nil {
		return nil, err
	}
	if schemas == nil {
		return nil, ErrMissingSchemas
	}
	env, entries, err := decodeEnvelope(data)
	if err != nil {
		return nil, err
	}
	signedBy, err := verifyManifest(env.Manifest, entries, trusted)
	if err != nil {
		return nil, err
	}
	body, err := decodeManifestBody(env.Manifest)
	if err != nil {
		return nil, err
	}
	releases, err := indexReleases(body.Releases, schemas)
	if err != nil {
		return nil, err
	}
	return &Manifest{signedBy: signedBy, releases: releases}, nil
}

// Lookup returns the trusted release for the game adapter and release ID.
// The returned Description is a copy the caller may keep or change.
func (m *Manifest) Lookup(gameAdapterID, releaseID string) (Release, bool) {
	release, ok := m.releases[releaseKey{gameAdapterID: gameAdapterID, releaseID: releaseID}]
	if !ok {
		return Release{}, false
	}
	release.Description = append(json.RawMessage(nil), release.Description...)
	return release, true
}

// SignedBy returns the key ID of the trusted key whose signature verified
// the manifest.
func (m *Manifest) SignedBy() string {
	return m.signedBy
}
