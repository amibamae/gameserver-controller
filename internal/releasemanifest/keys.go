package releasemanifest

import (
	"crypto/ed25519"
	"fmt"
)

// TrustedKey is an Ed25519 public key the caller trusts to sign release
// manifests, named by the key ID that signature entries refer to.
type TrustedKey struct {
	KeyID     string
	PublicKey ed25519.PublicKey
}

// trustedKeySet indexes validated trusted keys by key ID. The keys are copies,
// so later changes to the caller's slices cannot alter them.
func trustedKeySet(keys []TrustedKey) (map[string]ed25519.PublicKey, error) {
	if len(keys) == 0 {
		return nil, fmt.Errorf("%w: no trusted keys configured", ErrInvalidTrustedKeys)
	}
	set := make(map[string]ed25519.PublicKey, len(keys))
	for i, key := range keys {
		if err := checkTrustedKey(i, key, set); err != nil {
			return nil, err
		}
		set[key.KeyID] = append(ed25519.PublicKey(nil), key.PublicKey...)
	}
	return set, nil
}

func checkTrustedKey(index int, key TrustedKey, seen map[string]ed25519.PublicKey) error {
	if key.KeyID == "" {
		return fmt.Errorf("%w: trusted key %d has an empty key ID", ErrInvalidTrustedKeys, index)
	}
	if _, duplicate := seen[key.KeyID]; duplicate {
		return fmt.Errorf("%w: duplicate trusted key ID %q", ErrInvalidTrustedKeys, key.KeyID)
	}
	if len(key.PublicKey) != ed25519.PublicKeySize {
		return fmt.Errorf("%w: trusted key %q is not a %d-byte Ed25519 public key", ErrInvalidTrustedKeys, key.KeyID, ed25519.PublicKeySize)
	}
	return nil
}
