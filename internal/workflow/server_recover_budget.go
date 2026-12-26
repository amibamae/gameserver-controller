package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// BeforeAdapterDispatch spends one attempt of the server's persisted
// recovery budget immediately before the first mutation, the backend drain.
// It re-resolves the trusted profile, so a server that opted out after
// acceptance is not drained, and refuses a plan whose readiness assertion is
// about to expire. The claim is idempotent per operation, so a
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
	if err := checkRecoverLifetime(operation, profile, w.clock()); err != nil {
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

// recoverLifetimeMargin is the time kept, beyond the grace period, for the
// drain, the save, the start and the readiness check.
const recoverLifetimeMargin = 2 * time.Minute

// checkRecoverLifetime refuses to drain when the readiness assertion, whose
// expiry was fixed at planning, could expire before the backend is registered
// again. The game would then have restarted behind a drained backend. Slow
// adapter calls after this check can still use up the margin.
func checkRecoverLifetime(operation store.OperationRecord, profile ServerRecoverProfile, now time.Time) error {
	var input struct {
		Assertion struct {
			ExpiresAt string `json:"expires_at"`
		} `json:"readiness_assertion"`
	}
	if err := json.Unmarshal(operationStep(operation, recoverRegisterStep).Input, &input); err != nil {
		return errors.New("recorded registration has no readable readiness assertion")
	}
	expires, err := time.Parse(time.RFC3339Nano, input.Assertion.ExpiresAt)
	if err != nil {
		return errors.New("recorded readiness assertion has an invalid expiry")
	}
	needed := time.Duration(profile.GracePeriodSeconds)*time.Second + recoverLifetimeMargin
	if expires.Sub(now) < needed {
		return errors.New("too little of the readiness assertion's lifetime is left to restart and register the server again")
	}
	return nil
}
