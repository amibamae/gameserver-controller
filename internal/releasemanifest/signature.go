package releasemanifest

import (
	"crypto/ed25519"
	"encoding/base64"
	"fmt"

	"github.com/gowebpki/jcs"
)

// SignatureAlgorithm is the only signature algorithm this package verifies.
const SignatureAlgorithm = "ed25519"

// verifyManifest returns the key ID of the first signature entry that
// verifies the JCS canonical form of rawManifest under a trusted key.
func verifyManifest(rawManifest []byte, entries []signatureEntry, keys map[string]ed25519.PublicKey) (string, error) {
	canonical, err := jcs.Transform(rawManifest)
	if err != nil {
		return "", fmt.Errorf("%w: manifest cannot be canonicalized: %v", ErrInvalidManifest, err)
	}
	for _, entry := range entries {
		if signatureVerifies(canonical, entry, keys) {
			return entry.KeyID, nil
		}
	}
	return "", fmt.Errorf("%w: no signature verifies under a trusted key", ErrUntrusted)
}

// signatureVerifies reports whether entry is a valid Ed25519 signature over
// canonical by a trusted key. Entries with an unknown algorithm or key ID, or
// a signature that is not standard base64 of exactly 64 bytes, are ignored:
// they count as not verifying, and the caller fails closed if none verifies.
func signatureVerifies(canonical []byte, entry signatureEntry, keys map[string]ed25519.PublicKey) bool {
	if entry.Algorithm != SignatureAlgorithm {
		return false
	}
	key, trusted := keys[entry.KeyID]
	if !trusted {
		return false
	}
	signature, err := base64.StdEncoding.DecodeString(entry.Signature)
	if err != nil {
		return false // malformed base64 is ignored like any other unusable entry
	}
	if len(signature) != ed25519.SignatureSize {
		return false
	}
	return ed25519.Verify(key, canonical, signature)
}
