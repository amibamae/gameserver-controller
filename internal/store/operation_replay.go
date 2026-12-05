package store

import bolt "go.etcd.io/bbolt"

// LookupOperationReplay inspects an authenticated request's actor/key binding.
// A miss is advisory: AcceptOperation repeats this check in its write transaction.
func (s *BoltStore) LookupOperationReplay(actor string, proof IdempotencyProof) (StoredOperation, bool, error) {
	if err := validateIdempotencyProof(proof); err != nil {
		return StoredOperation{}, false, err
	}
	var prior *StoredOperation
	err := s.db.View(func(tx *bolt.Tx) error {
		if err := requireVerifierForEveryKeyVersion(tx, proof); err != nil {
			return err
		}
		operation, err := findReplayedOperation(tx, proof, actor)
		prior = operation
		return err
	})
	if err != nil || prior == nil {
		return StoredOperation{}, false, err
	}
	return *prior, true, nil
}
