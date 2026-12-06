package config

import (
	"encoding/base64"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func validReleaseManifest() ReleaseManifest {
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	return ReleaseManifest{Path: "releases.json", TrustedKeys: []ReleaseManifestKey{{KeyID: "release-2026", PublicKey: key}}}
}

func TestValidateReleaseManifestAcceptsUnsetAndValid(t *testing.T) {
	for name, manifest := range map[string]ReleaseManifest{"unset": {}, "valid": validReleaseManifest()} {
		var problems []string
		validateReleaseManifest(&problems, manifest)
		if len(problems) != 0 {
			t.Errorf("%s: validateReleaseManifest = %q, want none", name, problems)
		}
	}
}

// Each rule reports exactly its own message.
func TestValidateReleaseManifestReportsEachRule(t *testing.T) {
	short := base64.StdEncoding.EncodeToString(make([]byte, 31))
	tests := []struct {
		name   string
		mutate func(*ReleaseManifest)
		want   string
	}{
		{"keys without path", func(m *ReleaseManifest) { m.Path = " " }, "controller.release_manifest.path must be a non-empty local path"},
		{"remote path", func(m *ReleaseManifest) { m.Path = "https://example.invalid/releases.json" }, "controller.release_manifest.path must be a non-empty local path"},
		{"NUL in path", func(m *ReleaseManifest) { m.Path = "releases\x00.json" }, "controller.release_manifest.path must be a non-empty local path"},
		{"path without keys", func(m *ReleaseManifest) { m.TrustedKeys = nil }, "controller.release_manifest.trusted_keys must list at least one key"},
		{"empty key ID", func(m *ReleaseManifest) { m.TrustedKeys[0].KeyID = "" }, "controller.release_manifest.trusted_keys key_id values must be unique names"},
		{"key ID with space", func(m *ReleaseManifest) { m.TrustedKeys[0].KeyID = "release 2026" }, "controller.release_manifest.trusted_keys key_id values must be unique names"},
		{"key ID too long", func(m *ReleaseManifest) { m.TrustedKeys[0].KeyID = strings.Repeat("k", 65) }, "controller.release_manifest.trusted_keys key_id values must be unique names"},
		{"duplicate key ID", func(m *ReleaseManifest) { m.TrustedKeys = append(m.TrustedKeys, m.TrustedKeys[0]) }, "controller.release_manifest.trusted_keys key_id values must be unique names"},
		{"key not base64", func(m *ReleaseManifest) { m.TrustedKeys[0].PublicKey = "not base64!" }, "controller.release_manifest.trusted_keys public_key must be standard base64 of a 32-byte Ed25519 key"},
		{"key too short", func(m *ReleaseManifest) { m.TrustedKeys[0].PublicKey = short }, "controller.release_manifest.trusted_keys public_key must be standard base64 of a 32-byte Ed25519 key"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			manifest := validReleaseManifest()
			test.mutate(&manifest)
			var problems []string
			validateReleaseManifest(&problems, manifest)
			if !slices.Equal(problems, []string{test.want}) {
				t.Fatalf("validateReleaseManifest = %q, want [%q]", problems, test.want)
			}
		})
	}
}

// validateController runs the release manifest rules.
func TestValidateControllerChecksReleaseManifest(t *testing.T) {
	controller := exampleController(t)
	controller.ReleaseManifest = ReleaseManifest{Path: "releases.json"}
	var problems []string
	validateController(&problems, controller)
	const want = "controller.release_manifest.trusted_keys must list at least one key"
	if !slices.Contains(problems, want) {
		t.Fatalf("validateController problems = %q, want %q", problems, want)
	}
}

func TestReleaseManifestResolvesPathBesideConfig(t *testing.T) {
	configFile := filepath.Join("etc", "gsc", "controller.yaml")
	got := ReleaseManifest{Path: "releases.json"}.ResolvePath(configFile)
	if want := filepath.Join("etc", "gsc", "releases.json"); got != want {
		t.Fatalf("ResolvePath = %q, want %q", got, want)
	}
}
