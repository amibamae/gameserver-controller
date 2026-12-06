// Package releasemanifest loads and verifies signed release manifests.
//
// A release manifest is the only source of trusted pins (artifact checksums,
// URIs and the rest of a game.release.describe output) for game releases. An
// adapter's own game.release.describe output can never choose pins: the
// controller trusts a release description only when it appears in a manifest
// that carries a valid Ed25519 signature from a key the operator configured.
//
// The envelope holds the manifest and one or more signatures. Each signature
// covers the RFC 8785 (JCS) canonical form of the manifest member, so
// whitespace and member order do not affect verification. Signatures from
// unknown keys, with unknown algorithms or with malformed encodings are
// ignored; loading fails closed unless at least one signature verifies under
// a trusted key. Error messages name key IDs and release IDs but never carry
// signature bytes or key material.
package releasemanifest
