package config

import (
	"crypto/ed25519"
	"encoding/base64"
	"regexp"
	"strings"
)

// ReleaseManifest locates the signed release manifest that pins every
// trusted game release, and lists the keys allowed to sign it. The
// controller takes artifact pins only from a manifest that one of these keys
// signed, never from an adapter's own release description.
type ReleaseManifest struct {
	Path        string               `yaml:"path"`
	TrustedKeys []ReleaseManifestKey `yaml:"trusted_keys"`
}

// ReleaseManifestKey is one trusted signing key: an identifier and the
// standard base64 encoding of its 32-byte Ed25519 public key.
type ReleaseManifestKey struct {
	KeyID     string `yaml:"key_id"`
	PublicKey string `yaml:"public_key"`
}

var releaseManifestKeyIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// Configured reports whether any release manifest setting is present.
func (m ReleaseManifest) Configured() bool {
	return m.Path != "" || len(m.TrustedKeys) != 0
}

// ResolvePath returns the manifest path, resolved against the directory of
// the configuration file when it is relative.
func (m ReleaseManifest) ResolvePath(configFile string) string {
	return ResolveStateStorePath(configFile, m.Path)
}

func validateReleaseManifest(problems *[]string, manifest ReleaseManifest) {
	if !manifest.Configured() {
		return
	}
	requireConfig(problems, localConfigPath(manifest.Path), "controller.release_manifest.path must be a non-empty local path")
	requireConfig(problems, len(manifest.TrustedKeys) > 0, "controller.release_manifest.trusted_keys must list at least one key")
	seen := make(map[string]bool, len(manifest.TrustedKeys))
	for _, key := range manifest.TrustedKeys {
		requireConfig(problems, releaseManifestKeyIDPattern.MatchString(key.KeyID) && !seen[key.KeyID],
			"controller.release_manifest.trusted_keys key_id values must be unique names")
		requireConfig(problems, ed25519PublicKeyText(key.PublicKey),
			"controller.release_manifest.trusted_keys public_key must be standard base64 of a 32-byte Ed25519 key")
		seen[key.KeyID] = true
	}
}

func localConfigPath(path string) bool {
	path = strings.TrimSpace(path)
	return path != "" && !strings.ContainsRune(path, '\x00') && !strings.Contains(path, "://")
}

func ed25519PublicKeyText(text string) bool {
	decoded, err := base64.StdEncoding.DecodeString(text)
	return err == nil && len(decoded) == ed25519.PublicKeySize
}
