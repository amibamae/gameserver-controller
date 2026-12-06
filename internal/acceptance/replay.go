package acceptance

import (
	"context"
	"fmt"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// ReplayAuthorizer checks the current permissions, workflow availability and
// network prerequisites before exposing a retained request's outcome. An
// authorizer that needs a newly resolved plan keeps the full acceptance path.
type ReplayAuthorizer interface {
	AuthorizeReplay(context.Context, string, store.OperationRecord) error
}

func (s *Service) requestProof(record store.OperationRecord) (store.IdempotencyProof, error) {
	binding, err := requestBinding(record)
	if err != nil {
		return store.IdempotencyProof{}, err
	}
	proof, err := s.keyring.Proof(record.ActorID, record.IdempotencyKey, binding)
	if err != nil {
		return store.IdempotencyProof{}, fmt.Errorf("prepare idempotency verifier: %w", err)
	}
	return proof, nil
}

func (s *Service) authorizedReplay(ctx context.Context, record store.OperationRecord, proof store.IdempotencyProof) (store.StoredOperation, bool, error) {
	authorizer, ok := s.authorizer.(ReplayAuthorizer)
	if !ok {
		return store.StoredOperation{}, false, nil
	}
	if err := ctx.Err(); err != nil {
		return store.StoredOperation{}, false, err
	}
	if err := authorizer.AuthorizeReplay(ctx, record.ActorID, record); err != nil {
		return store.StoredOperation{}, false, fmt.Errorf("authorize replay: %w", err)
	}
	return s.store.LookupOperationReplay(record.ActorID, proof)
}
