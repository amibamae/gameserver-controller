package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/releasemanifest"
	"github.com/gowebpki/jcs"
)

const rehearsalBytes = "synthetic Paper binary"
const rehearsalURI = "https://artifacts.example.test/paper-1.21.11-build-3.jar"

// Sign a protocol example with a fresh, in-memory test identity. No signing
// material is needed by the command or written to the release directory.
func signedRehearsalRelease(t *testing.T) (string, string) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	example, err := os.ReadFile(filepath.Join("..", "..", "protocol", "examples", "game-release-describe-output.json"))
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(rehearsalBytes)))
	release := strings.Replace(string(example), strings.Repeat("a", 64), digest, 1)
	// The other signed entry must not authorize a different artifact ID,
	// even when its own digest and the local file agree.
	other := fmt.Sprintf(`{"artifact_id":"other","artifact_uri":"https://other.invalid/a.jar","checksum":{"algorithm":"sha256","digest":"%x"}}`, sha256.Sum256([]byte("other bytes")))
	release = strings.Replace(release, `"artifacts": [`, `"artifacts": [`+other+",", 1)
	body := fmt.Sprintf(`{"format":%q,"releases":[%s]}`, releasemanifest.FormatV1, release)
	canonical, err := jcs.Transform([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	signature := base64.StdEncoding.EncodeToString(ed25519.Sign(private, canonical))
	envelope := fmt.Sprintf(`{"manifest":%s,"signatures":[{"key_id":"test","algorithm":"ed25519","signature":%q}]}`, body, signature)
	settings := fmt.Sprintf("controller:\n  release_manifest:\n    path: releases.json\n    trusted_keys: [{key_id: test, public_key: %q}]", base64.StdEncoding.EncodeToString(public))
	cfg := strings.NewReplacer("controller:", settings, "game.paper", "game.minecraft-paper",
		"paper-example", "paper-1.21.11-build-3", "https://example.invalid/paper.jar", rehearsalURI,
		strings.Repeat("b", 64), digest).Replace(rehearsalInput(t, "rehearsal.yaml"))
	return cfg, envelope
}

func TestRehearsalRelease(t *testing.T) {
	cfg, envelope := signedRehearsalRelease(t)
	// Same manifest, algorithm and key ID, signed by a different key.
	_, impostor := signedRehearsalRelease(t)
	const id = "paper-server-jar"
	otherDigest := strings.Replace(cfg, fmt.Sprintf("%x", sha256.Sum256([]byte(rehearsalBytes))),
		fmt.Sprintf("%x", sha256.Sum256([]byte("other bytes"))), 1)
	const mismatch = "configured artifact does not match the selected signed release artifact"
	const unavailable = "could not verify the configured signed release manifest"
	const unknown = "selected game adapter and release are absent from the signed manifest"
	for _, tc := range []struct{ name, config, manifest, artifact, content, want string }{
		{"match", cfg, envelope, id, rehearsalBytes, ""},
		{"untrusted signer with trusted key ID", cfg, impostor, id, rehearsalBytes, unavailable},
		{"excess capacity", strings.Replace(cfg, "capacity_limit: 1", "capacity_limit: 2", 1), envelope, id, rehearsalBytes, "rehearsal requires capacity_limit and capacity_group_limit of one"},
		{"destroy enabled", strings.Replace(cfg, "provider: vultr", "provider: vultr\n        allow_destroy: true", 1), envelope, id, rehearsalBytes, "disable destroy and idle shutdown for rehearsal"},
		{"idle shutdown enabled", strings.Replace(cfg, "lifecycle:", "lifecycle:\n      idle_shutdown: 30m", 1), envelope, id, rehearsalBytes, "disable destroy and idle shutdown for rehearsal"},
		{"no manifest", rehearsalInput(t, "rehearsal.yaml"), "", id, rehearsalBytes, "rehearsal release requires controller.release_manifest"},
		{"tampered manifest", cfg, strings.Replace(envelope, rehearsalURI, "https://other.invalid/a.jar", 1), id, rehearsalBytes, unavailable},
		{"wrong release", strings.Replace(cfg, "paper-1.21.11-build-3", "other", 1), envelope, id, rehearsalBytes, unknown},
		{"wrong adapter", strings.ReplaceAll(cfg, "game.minecraft-paper", "game.other"), envelope, id, rehearsalBytes, unknown},
		{"wrong ID", cfg, envelope, "other", rehearsalBytes, mismatch},
		{"wrong URI", strings.Replace(cfg, rehearsalURI, "https://other.invalid/a.jar", 1), envelope, id, rehearsalBytes, mismatch},
		{"wrong algorithm", strings.Replace(cfg, "algorithm: sha256", "algorithm: md5", 1), envelope, id, rehearsalBytes, mismatch},
		{"crossed pins", otherDigest, envelope, id, "other bytes", mismatch},
		{"second signed entry", strings.Replace(otherDigest, rehearsalURI, "https://other.invalid/a.jar", 1), envelope, "other", "other bytes", ""},
		{"unknown ID", cfg, envelope, "unlisted", rehearsalBytes, mismatch},
		{"missing manifest file", cfg, "", id, rehearsalBytes, unavailable},
		{"changed file", cfg, envelope, id, "different bytes", "local artifact SHA-256 does not match the signed release"},
		{"missing file", cfg, envelope, id, "", "Paper artifact is unavailable or not a regular file"},
		{"production", strings.Replace(cfg, "classification: staging, production_backup_access: none", "classification: production, production_backup_access: read_write", 1), "", id, "", "rehearsal requires a staging target without production backup access"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, data := range map[string]string{"controller.yaml": tc.config, "releases.json": tc.manifest, "paper.jar": tc.content} {
				if data != "" {
					writeReleaseFile(t, filepath.Join(dir, name), data)
				}
			}
			var out, stderr bytes.Buffer
			args := []string{"rehearsal-release", filepath.Join(dir, "controller.yaml"), tc.artifact, filepath.Join(dir, "paper.jar")}
			err := run(args, &out, &stderr)
			if tc.want == "" {
				if err != nil || out.String() != "local artifact matches the signed rehearsal release\n" || stderr.Len() != 0 {
					t.Fatalf("unexpected result: %v, %q, %q", err, out.String(), stderr.String())
				}
			} else if err == nil || err.Error() != tc.want || out.Len() != 0 || stderr.Len() != 0 {
				t.Fatalf("got %v, %q, %q, want only %q", err, out.String(), stderr.String(), tc.want)
			}
		})
	}
}

func writeReleaseFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}
