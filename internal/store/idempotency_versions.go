package store

import (
	"fmt"
	"slices"

	bolt "go.etcd.io/bbolt"
)

// RequireIdempotencyKeyVersions checks that the controller can verify every
// key version already recorded by the installation before it recovers work.
func (s *BoltStore) RequireIdempotencyKeyVersions(available []string) error {
	return s.db.View(func(tx *bolt.Tx) error {
		return requireIdempotencyKeyVersions(tx, func(version string) bool {
			return slices.Contains(available, version)
		})
	})
}

// Keep checking each proof so a request can find a replay under an older key.
func requireVerifierForEveryKeyVersion(tx *bolt.Tx, proof IdempotencyProof) error {
	return requireIdempotencyKeyVersions(tx, func(version string) bool {
		_, ok := findVerifier(proof, version)
		return ok
	})
}

func requireIdempotencyKeyVersions(tx *bolt.Tx, available func(string) bool) error {
	cursor := tx.Bucket(keyVersionsBucket).Cursor()
	for version, _ := cursor.First(); version != nil; version, _ = cursor.Next() {
		if !available(string(version)) {
			return fmt.Errorf("%w: %s", ErrKeyVersionMissing, version)
		}
	}
	return nil
}
