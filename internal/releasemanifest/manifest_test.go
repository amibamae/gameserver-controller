package releasemanifest

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func TestLoadValidManifest(t *testing.T) {
	manifest := manifestJSON(validRelease, withReleaseID("paper-1.21.11-build-4"))
	loaded, err := Load(signedEnvelope(t, manifest), trustedKeys(), testRegistry(t))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := loaded.SignedBy(); got != trustedKeyID {
		t.Fatalf("SignedBy = %q, want %q", got, trustedKeyID)
	}
	release, ok := loaded.Lookup("game.minecraft-paper", "paper-1.21.11-build-3")
	if !ok {
		t.Fatal("Lookup missed a listed release")
	}
	if release.GameAdapterID != "game.minecraft-paper" || release.ReleaseID != "paper-1.21.11-build-3" {
		t.Fatalf("Lookup identity = %q/%q", release.GameAdapterID, release.ReleaseID)
	}
	if string(release.Description) != validRelease {
		t.Fatalf("Description is not the exact release bytes:\n%s", release.Description)
	}
	if _, ok := loaded.Lookup("game.minecraft-paper", "paper-1.21.11-build-4"); !ok {
		t.Fatal("Lookup missed the second release")
	}
}

func TestLookupMisses(t *testing.T) {
	loaded, err := Load(signedEnvelope(t, manifestJSON(validRelease)), trustedKeys(), testRegistry(t))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for _, query := range [][2]string{
		{"game.minecraft-paper", "paper-1.21.11-build-9"},
		{"game.other", "paper-1.21.11-build-3"},
	} {
		if release, ok := loaded.Lookup(query[0], query[1]); ok || release.Description != nil {
			t.Fatalf("Lookup(%q, %q) = %+v, %v; want miss", query[0], query[1], release, ok)
		}
	}
}

func TestLookupReturnsCopy(t *testing.T) {
	loaded, err := Load(signedEnvelope(t, manifestJSON(validRelease)), trustedKeys(), testRegistry(t))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	first, _ := loaded.Lookup("game.minecraft-paper", "paper-1.21.11-build-3")
	first.Description[0] = 'X'
	second, _ := loaded.Lookup("game.minecraft-paper", "paper-1.21.11-build-3")
	if string(second.Description) != validRelease {
		t.Fatal("changing a looked-up Description changed the manifest")
	}
}

func TestLoadCopiesTrustedKeys(t *testing.T) {
	keys := trustedKeys()
	data := signedEnvelope(t, manifestJSON(validRelease))
	set, err := trustedKeySet(keys)
	if err != nil {
		t.Fatalf("trustedKeySet: %v", err)
	}
	keys[0].PublicKey[0] ^= 0xff
	entries := []signatureEntry{{KeyID: trustedKeyID, Algorithm: SignatureAlgorithm, Signature: signManifest(t, privateKey(1), manifestJSON(validRelease))}}
	if _, err := verifyManifest([]byte(manifestJSON(validRelease)), entries, set); err != nil {
		t.Fatalf("changing the caller's key changed the trusted set: %v", err)
	}
	if _, err := Load(data, keys, testRegistry(t)); !errors.Is(err, ErrUntrusted) {
		t.Fatalf("Load with altered key = %v, want ErrUntrusted", err)
	}
}

// TestLoadVerifiesCanonicalForm proves the signature covers the JCS form: the
// same manifest with other whitespace and member order still verifies.
func TestLoadVerifiesCanonicalForm(t *testing.T) {
	signature := signManifest(t, privateKey(1), manifestJSON(validRelease))
	reordered := "{\n\t\"releases\" : [\n" + validRelease + "\n],\n\t\"format\":\"" + FormatV1 + "\"\n}"
	data := envelopeJSON(reordered, signatureJSON(trustedKeyID, SignatureAlgorithm, signature))
	loaded, err := Load(data, trustedKeys(), testRegistry(t))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.SignedBy() != trustedKeyID {
		t.Fatalf("SignedBy = %q", loaded.SignedBy())
	}
}

func TestLoadSkipsUnusableSignatures(t *testing.T) {
	manifest := manifestJSON(validRelease)
	data := envelopeJSON(manifest,
		signatureJSON("unknown-key", SignatureAlgorithm, signManifest(t, privateKey(3), manifest)),
		signatureJSON(trustedKeyID, "rsa-pss", signManifest(t, privateKey(1), manifest)),
		signatureJSON(otherKeyID, SignatureAlgorithm, signManifest(t, privateKey(2), manifest)),
	)
	loaded, err := Load(data, trustedKeys(), testRegistry(t))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.SignedBy() != otherKeyID {
		t.Fatalf("SignedBy = %q, want %q", loaded.SignedBy(), otherKeyID)
	}
}

func TestLoadUntrusted(t *testing.T) {
	manifest := manifestJSON(validRelease)
	good := signManifest(t, privateKey(1), manifest)
	tampered := strings.Replace(manifest, "aaaaaaaa", "aaaaaaab", 1)
	short := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, ed25519.SignatureSize-1))
	cases := map[string][]byte{
		"tampered checksum":    envelopeJSON(tampered, signatureJSON(trustedKeyID, SignatureAlgorithm, good)),
		"untrusted key only":   envelopeJSON(manifest, signatureJSON("unknown-key", SignatureAlgorithm, signManifest(t, privateKey(3), manifest))),
		"unknown algorithm":    envelopeJSON(manifest, signatureJSON(trustedKeyID, "ed448", good)),
		"malformed base64":     envelopeJSON(manifest, signatureJSON(trustedKeyID, SignatureAlgorithm, "not*base64")),
		"wrong length":         envelopeJSON(manifest, signatureJSON(trustedKeyID, SignatureAlgorithm, short)),
		"signed by other key":  envelopeJSON(manifest, signatureJSON(trustedKeyID, SignatureAlgorithm, signManifest(t, privateKey(2), manifest))),
		"empty key ID entry":   envelopeJSON(manifest, `{"algorithm": "ed25519", "signature": "`+good+`"}`),
		"unpadded base64 only": envelopeJSON(manifest, signatureJSON(trustedKeyID, SignatureAlgorithm, strings.TrimRight(good, "="))),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Load(data, trustedKeys(), testRegistry(t))
			assertError(t, err, ErrUntrusted, "releasemanifest: untrusted manifest: no signature verifies under a trusted key")
		})
	}
}

func assertError(t *testing.T, err, sentinel error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want %q", want)
	}
	if !errors.Is(err, sentinel) {
		t.Fatalf("error %q does not wrap %q", err, sentinel)
	}
	if err.Error() != want {
		t.Fatalf("error = %q\nwant    %q", err.Error(), want)
	}
}
