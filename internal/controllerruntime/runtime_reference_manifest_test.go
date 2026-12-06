package controllerruntime

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gowebpki/jcs"

	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/releasemanifest"
	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
)

const referenceManifestKeyID = "reference-release-key"

func referenceManifestKey(seed byte) ed25519.PrivateKey {
	return ed25519.NewKeyFromSeed(bytes.Repeat([]byte{seed}, ed25519.SeedSize))
}

// referenceSignedRelease describes the release that the scripted game.install
// installs: one server-jar artifact with referenceArtifactChecksum.
func referenceSignedRelease() referenceDocument {
	return referenceDocument{"game_adapter_id": referenceGame, "game_name": "Paper", "release_id": referenceRelease, "game_version": "1.21.4",
		"targets":                       []referenceDocument{{"os_family": "linux", "architecture": "x86_64"}},
		"artifacts":                     []referenceDocument{{"artifact_id": "server-jar", "artifact_uri": referenceArtifactURI, "checksum": referenceArtifactChecksum()}},
		"runtime_requirements":          []referenceDocument{{"runtime_id": "java", "version_requirement": "21"}},
		"configuration_schema_uri":      "https://example.invalid/config.schema.json",
		"configuration_schema_checksum": referenceDocument{"algorithm": "sha256", "digest": strings.Repeat("c", 64)},
		"data_format":                   referenceDocument{"format_id": "paper-world", "version": "1"}, "required_execution_capabilities": []string{"systemd"}}
}

// signedReferenceManifest returns a release manifest envelope for releases,
// signed by the key derived from seed.
func signedReferenceManifest(t *testing.T, seed byte, releases ...referenceDocument) []byte {
	t.Helper()
	manifest, err := json.Marshal(referenceDocument{"format": releasemanifest.FormatV1, "releases": releases})
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := jcs.Transform(manifest)
	if err != nil {
		t.Fatal(err)
	}
	signature := base64.StdEncoding.EncodeToString(ed25519.Sign(referenceManifestKey(seed), canonical))
	envelope, err := json.Marshal(referenceDocument{"manifest": json.RawMessage(manifest),
		"signatures": []referenceDocument{{"key_id": referenceManifestKeyID, "algorithm": releasemanifest.SignatureAlgorithm, "signature": signature}}})
	if err != nil {
		t.Fatal(err)
	}
	return envelope
}

func referenceManifestSettings() config.ReleaseManifest {
	public := referenceManifestKey(1).Public().(ed25519.PublicKey)
	return config.ReleaseManifest{Path: "releases.json", TrustedKeys: []config.ReleaseManifestKey{
		{KeyID: referenceManifestKeyID, PublicKey: base64.StdEncoding.EncodeToString(public)}}}
}

// releaseManifestYAML writes the signed reference manifest beside the
// controller configuration and returns its controller settings.
func (f referenceFixture) releaseManifestYAML(t *testing.T) string {
	t.Helper()
	f.writeReleaseManifest(t, signedReferenceManifest(t, 1, referenceSignedRelease()))
	key := referenceManifestSettings().TrustedKeys[0]
	return "  release_manifest:\n    path: releases.json\n    trusted_keys: [{key_id: " + key.KeyID + ", public_key: \"" + key.PublicKey + "\"}]\n"
}

func (f referenceFixture) writeReleaseManifest(t *testing.T, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, "releases.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadReleaseManifestVerifiesConfiguredManifest(t *testing.T) {
	f := prepareReferenceFixture(t)
	f.writeReleaseManifest(t, signedReferenceManifest(t, 1, referenceSignedRelease()))
	manifest, err := loadReleaseManifest(referenceManifestSettings(), f.configPath, referenceManifestSchemas(t))
	if err != nil || manifest.SignedBy() != referenceManifestKeyID {
		t.Fatalf("loadReleaseManifest = %v, %v; want a manifest signed by %q", manifest, err, referenceManifestKeyID)
	}
	description, err := referenceReleaseDescription(manifest, referenceGame, referenceRelease)
	if err != nil || !bytes.Contains(description, []byte(`"release_id":"`+referenceRelease+`"`)) {
		t.Fatalf("referenceReleaseDescription = %s, %v", description, err)
	}
	if manifest, err := loadReleaseManifest(config.ReleaseManifest{}, f.configPath, referenceManifestSchemas(t)); manifest != nil || err != nil {
		t.Fatalf("unconfigured loadReleaseManifest = %v, %v; want nil, nil", manifest, err)
	}
}

func TestLoadReleaseManifestRefusals(t *testing.T) {
	f := prepareReferenceFixture(t)
	badKey := referenceManifestSettings()
	badKey.TrustedKeys[0].PublicKey = "not base64!"
	missing := referenceManifestSettings()
	missing.Path = "absent.json"
	f.writeReleaseManifest(t, signedReferenceManifest(t, 2, referenceSignedRelease()))
	cases := []struct {
		name     string
		settings config.ReleaseManifest
		want     string
	}{
		{"undecodable key", badKey, `controller.release_manifest.trusted_keys "reference-release-key" public_key is not base64`},
		{"missing file", missing, "read controller.release_manifest: "},
		{"untrusted signer", referenceManifestSettings(), "controller.release_manifest: releasemanifest: untrusted manifest"},
	}
	for _, tc := range cases {
		manifest, err := loadReleaseManifest(tc.settings, f.configPath, referenceManifestSchemas(t))
		if manifest != nil || err == nil || !strings.HasPrefix(err.Error(), tc.want) {
			t.Errorf("%s: loadReleaseManifest = %v, %v; want error starting %q", tc.name, manifest, err, tc.want)
		}
	}
}

func TestReferenceReleaseDescriptionRequiresSignedRelease(t *testing.T) {
	f := prepareReferenceFixture(t)
	f.writeReleaseManifest(t, signedReferenceManifest(t, 1, referenceSignedRelease()))
	manifest, err := loadReleaseManifest(referenceManifestSettings(), f.configPath, referenceManifestSchemas(t))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name     string
		manifest *releasemanifest.Manifest
		release  string
		want     string
	}{
		{"no manifest", nil, referenceRelease, "game_release_id requires controller.release_manifest"},
		{"unsigned release", manifest, "paper-reference-2", `game release "paper-reference-2" for game.paper is not in the signed release manifest`},
	}
	for _, tc := range cases {
		description, err := referenceReleaseDescription(tc.manifest, referenceGame, tc.release)
		if description != nil || err == nil || err.Error() != tc.want {
			t.Errorf("%s: referenceReleaseDescription = %s, %v; want %q", tc.name, description, err, tc.want)
		}
	}
}

// A reference server cannot start without a signed pin for its release.
func TestReferenceControllerRefusesReleaseWithoutSignedManifest(t *testing.T) {
	f := prepareReferenceFixture(t)
	text := f.configText(t, false)
	without := strings.Replace(text, f.releaseManifestYAML(t), "", 1)
	if without == text {
		t.Fatal("fixture configuration has no release_manifest block")
	}
	_, err := f.build(t, f.load(t, without), f.credentials)
	const want = "server " + referenceServer + " lifecycle.reference: game_release_id requires controller.release_manifest"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("build = %v, want %q", err, want)
	}
	other := referenceSignedRelease()
	other["release_id"] = "paper-reference-2"
	f.writeReleaseManifest(t, signedReferenceManifest(t, 1, other))
	_, err = f.build(t, f.load(t, text), f.credentials)
	const unsigned = "server " + referenceServer + " lifecycle.reference: game release \"" + referenceRelease + "\" for " + referenceGame + " is not in the signed release manifest"
	if err == nil || !strings.Contains(err.Error(), unsigned) {
		t.Fatalf("build with another signed release = %v, want %q", err, unsigned)
	}
}

func referenceManifestSchemas(t *testing.T) *schemaregistry.Registry {
	t.Helper()
	schemas, err := schemaregistry.Load()
	if err != nil {
		t.Fatalf("load schema registry: %v", err)
	}
	return schemas
}
