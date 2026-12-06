package workflow

import (
	"context"
	"errors"
	"fmt"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// BeforeAdapterDispatch spends one attempt of the server's persisted
// recovery budget immediately before the first mutation, the backend drain.
// It re-resolves the trusted profile, so a server that opted out after
// acceptance is not drained. The claim is idempotent per operation, so a
// controller restart cannot spend a second attempt for the same operation.
func (w *ServerRecoverWorkflow) BeforeAdapterDispatch(ctx context.Context, operation store.OperationRecord, step store.OperationStep) error {
	if step.StepID != recoverDrainStep {
		return nil
	}
	if ctx == nil || w == nil {
		return errors.New("server.recover budget claim requires a workflow and context")
	}
	stored, err := w.servers.GetLogicalServer(operation.Target.EnvironmentID, operation.Target.ServerID)
	if err != nil {
		return err
	}
	profile, err := resolveTrustedProfile(ctx, stored.Record, w.profiles.ResolveServerRecover, validateRecoverProfile, "recover")
	if err != nil {
		return err
	}
	_, err = w.budget.ClaimRecoveryAttempt(store.RecoveryAttemptClaim{
		EnvironmentID: operation.Target.EnvironmentID, ServerID: operation.Target.ServerID,
		OperationID: operation.OperationID, At: w.clock(), Policy: profile.Budget,
	})
	if err != nil {
		return fmt.Errorf("claim recovery attempt: %w", err)
	}
	return nil
}
