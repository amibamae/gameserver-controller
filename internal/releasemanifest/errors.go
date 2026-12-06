package releasemanifest

import "errors"

var (
	// ErrInvalidTrustedKeys reports a trusted-key list the caller supplied
	// that is empty, repeats a key ID or holds a malformed key.
	ErrInvalidTrustedKeys = errors.New("releasemanifest: invalid trusted keys")
	// ErrMissingSchemas reports that no schema registry was supplied.
	ErrMissingSchemas = errors.New("releasemanifest: schema registry is required")
	// ErrInvalidManifest reports an envelope or manifest that is malformed or
	// breaks a manifest rule.
	ErrInvalidManifest = errors.New("releasemanifest: invalid manifest")
	// ErrUntrusted reports a manifest that no trusted key has signed.
	ErrUntrusted = errors.New("releasemanifest: untrusted manifest")
)
