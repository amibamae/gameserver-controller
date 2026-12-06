package releasemanifest

import (
	"crypto/ed25519"
	"strings"
	"testing"
)

func TestLoadRejectsInvalidEnvelopes(t *testing.T) {
	manifest := manifestJSON(validRelease)
	signature := signatureJSON(trustedKeyID, SignatureAlgorithm, signManifest(t, privateKey(1), manifest))
	cases := []struct {
		name string
		data []byte
		want string
	}{
		{"empty signatures", envelopeJSON(manifest), "releasemanifest: invalid manifest: envelope has no signatures"},
		{"missing manifest", []byte(`{"signatures": [` + signature + `]}`), "releasemanifest: invalid manifest: envelope has no manifest"},
		{"duplicate signature key ID", envelopeJSON(manifest, signature, signature), `releasemanifest: invalid manifest: more than one signature for key "release-2026"`},
		{"unknown top-level member", []byte(`{"manifest": ` + manifest + `, "signatures": [` + signature + `], "comment": "x"}`), `releasemanifest: invalid manifest: envelope has unknown member "comment"`},
		{"member name in other case", []byte(`{"Manifest": ` + manifest + `, "signatures": [` + signature + `]}`), `releasemanifest: invalid manifest: envelope has unknown member "Manifest"`},
		{"duplicate top-level name", []byte(`{"manifest": ` + manifest + `, "manifest": ` + manifest + `, "signatures": [` + signature + `]}`), `releasemanifest: invalid manifest: envelope: duplicate JSON object property: "manifest"`},
		{"duplicate nested name", envelopeJSON(`{"format": "x", "format": "y", "releases": []}`, signature), `releasemanifest: invalid manifest: envelope: duplicate JSON object property: "format"`},
		{"trailing data", append(envelopeJSON(manifest, signature), []byte(" {}")...), "releasemanifest: invalid manifest: envelope: trailing data after JSON value"},
		{"envelope not an object", []byte(`[]`), "releasemanifest: invalid manifest: envelope must be a JSON object"},
		{"signatures wrong type", []byte(`{"manifest": ` + manifest + `, "signatures": "x"}`), "releasemanifest: invalid manifest: envelope has a member of the wrong JSON type"},
		{"signature not an object", envelopeJSON(manifest, `"x"`), "releasemanifest: invalid manifest: signature 0 must be a JSON object"},
		{"signature unknown member", envelopeJSON(manifest, `{"key_id": "k", "algorithm": "ed25519", "signature": "", "note": 1}`), `releasemanifest: invalid manifest: signature 0 has unknown member "note"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(tc.data, trustedKeys(), testRegistry(t))
			assertError(t, err, ErrInvalidManifest, tc.want)
		})
	}
}

func TestLoadRejectsInvalidManifests(t *testing.T) {
	twoArtifacts := strings.Replace(validRelease, `"artifacts": [`, `"artifacts": [
    {
      "artifact_id": "paper-server-jar",
      "artifact_uri": "https://artifacts.example.test/other.jar",
      "checksum": {"algorithm": "sha256", "digest": "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"}
    },`, 1)
	noGameName := strings.Replace(validRelease, `"game_name": "Minecraft Java Edition",`, "", 1)
	schemaID := "urn:gameserver-controller:" + testRegistry(t).ProtocolVersion() + ":game:release-describe-output"
	cases := []struct {
		name     string
		manifest string
		want     string
	}{
		{"wrong format", `{"format": "gameserver-controller.release-manifest.v2", "releases": [` + validRelease + `]}`, `releasemanifest: invalid manifest: format "gameserver-controller.release-manifest.v2" is not "gameserver-controller.release-manifest.v1"`},
		{"empty releases", manifestJSON(), "releasemanifest: invalid manifest: manifest lists no releases"},
		{"manifest not an object", `null`, "releasemanifest: invalid manifest: manifest must be a JSON object"},
		{"manifest unknown member", `{"format": "` + FormatV1 + `", "releases": [` + validRelease + `], "extra": true}`, `releasemanifest: invalid manifest: manifest has unknown member "extra"`},
		{"format wrong type", `{"format": 1, "releases": [` + validRelease + `]}`, "releasemanifest: invalid manifest: manifest has a member of the wrong JSON type"},
		{"duplicate release", manifestJSON(validRelease, validRelease), `releasemanifest: invalid manifest: release "paper-1.21.11-build-3" of game adapter "game.minecraft-paper" is listed more than once`},
		{"duplicate artifact ID", manifestJSON(twoArtifacts), `releasemanifest: invalid manifest: release "paper-1.21.11-build-3" repeats artifact ID "paper-server-jar"`},
		{"schema-invalid release", manifestJSON(validRelease, noGameName), "releasemanifest: invalid manifest: release 1: schema \"" + schemaID +
			"\": jsonschema validation failed with '" + schemaID + "#'\n- at '': missing property 'game_name'"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(signedEnvelope(t, tc.manifest), trustedKeys(), testRegistry(t))
			assertError(t, err, ErrInvalidManifest, tc.want)
		})
	}
}

func TestLoadRejectsInvalidTrustedKeys(t *testing.T) {
	key := privateKey(1).Public().(ed25519.PublicKey)
	cases := []struct {
		name string
		keys []TrustedKey
		want string
	}{
		{"nil", nil, "releasemanifest: invalid trusted keys: no trusted keys configured"},
		{"empty", []TrustedKey{}, "releasemanifest: invalid trusted keys: no trusted keys configured"},
		{"empty key ID", []TrustedKey{{KeyID: "", PublicKey: key}}, "releasemanifest: invalid trusted keys: trusted key 0 has an empty key ID"},
		{"duplicate key ID", []TrustedKey{{KeyID: "a", PublicKey: key}, {KeyID: "a", PublicKey: key}}, `releasemanifest: invalid trusted keys: duplicate trusted key ID "a"`},
		{"short key", []TrustedKey{{KeyID: "a", PublicKey: key[:31]}}, `releasemanifest: invalid trusted keys: trusted key "a" is not a 32-byte Ed25519 public key`},
		{"long key", []TrustedKey{{KeyID: "a", PublicKey: append(append(ed25519.PublicKey(nil), key...), 0)}}, `releasemanifest: invalid trusted keys: trusted key "a" is not a 32-byte Ed25519 public key`},
	}
	data := signedEnvelope(t, manifestJSON(validRelease))
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(data, tc.keys, testRegistry(t))
			assertError(t, err, ErrInvalidTrustedKeys, tc.want)
		})
	}
}

func TestLoadRequiresSchemaRegistry(t *testing.T) {
	_, err := Load(signedEnvelope(t, manifestJSON(validRelease)), trustedKeys(), nil)
	assertError(t, err, ErrMissingSchemas, "releasemanifest: schema registry is required")
}
