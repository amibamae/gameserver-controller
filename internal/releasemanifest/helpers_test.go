package releasemanifest

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"strings"
	"sync"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
	"github.com/gowebpki/jcs"
)

// validRelease is protocol/examples/game-release-describe-output.json.
const validRelease = `{
  "game_adapter_id": "game.minecraft-paper",
  "game_name": "Minecraft Java Edition",
  "release_id": "paper-1.21.11-build-3",
  "game_version": "1.21.11+build.3",
  "targets": [{"os_family": "linux", "architecture": "x86_64"}],
  "artifacts": [
    {
      "artifact_id": "paper-server-jar",
      "artifact_uri": "https://artifacts.example.test/paper-1.21.11-build-3.jar",
      "checksum": {
        "algorithm": "sha256",
        "digest": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
      }
    }
  ],
  "runtime_requirements": [{"runtime_id": "java", "version_requirement": "21"}],
  "configuration_schema_uri": "urn:game.minecraft-paper:configuration:paper-1.21.11-build-3",
  "configuration_schema_checksum": {
    "algorithm": "sha256",
    "digest": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
  },
  "data_format": {"format_id": "minecraft-java-world", "version": "region-v1"},
  "required_execution_capabilities": [
    "execution.unit.inspect",
    "execution.unit.start",
    "execution.unit.graceful_stop"
  ]
}`

const (
	trustedKeyID = "release-2026"
	otherKeyID   = "release-2027"
)

var (
	registryOnce sync.Once
	registry     *schemaregistry.Registry
	registryErr  error
)

func testRegistry(t *testing.T) *schemaregistry.Registry {
	t.Helper()
	registryOnce.Do(func() { registry, registryErr = schemaregistry.Load() })
	if registryErr != nil {
		t.Fatalf("load schema registry: %v", registryErr)
	}
	return registry
}

func privateKey(seed byte) ed25519.PrivateKey {
	return ed25519.NewKeyFromSeed(bytes.Repeat([]byte{seed}, ed25519.SeedSize))
}

func trustedKeys() []TrustedKey {
	return []TrustedKey{
		{KeyID: trustedKeyID, PublicKey: privateKey(1).Public().(ed25519.PublicKey)},
		{KeyID: otherKeyID, PublicKey: privateKey(2).Public().(ed25519.PublicKey)},
	}
}

// signManifest returns the standard base64 Ed25519 signature by key over the
// JCS canonical form of manifest.
func signManifest(t *testing.T, key ed25519.PrivateKey, manifest string) string {
	t.Helper()
	canonical, err := jcs.Transform([]byte(manifest))
	if err != nil {
		t.Fatalf("canonicalize manifest: %v", err)
	}
	return base64.StdEncoding.EncodeToString(ed25519.Sign(key, canonical))
}

func manifestJSON(releases ...string) string {
	return `{"format": "` + FormatV1 + `", "releases": [` + strings.Join(releases, ",") + `]}`
}

func signatureJSON(keyID, algorithm, signature string) string {
	return `{"key_id": "` + keyID + `", "algorithm": "` + algorithm + `", "signature": "` + signature + `"}`
}

func envelopeJSON(manifest string, signatures ...string) []byte {
	return []byte(`{"manifest": ` + manifest + `, "signatures": [` + strings.Join(signatures, ",") + `]}`)
}

// signedEnvelope signs manifest with the trusted key and wraps it.
func signedEnvelope(t *testing.T, manifest string) []byte {
	t.Helper()
	return envelopeJSON(manifest, signatureJSON(trustedKeyID, SignatureAlgorithm, signManifest(t, privateKey(1), manifest)))
}

func withReleaseID(releaseID string) string {
	return strings.Replace(validRelease, `"release_id": "paper-1.21.11-build-3"`, `"release_id": "`+releaseID+`"`, 1)
}
