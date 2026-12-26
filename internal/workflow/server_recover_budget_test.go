package workflow

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// claimEarlierRecovery spends one budget attempt for another operation.
func claimEarlierRecovery(t *testing.T, f *recoverFixture, operationID string, at time.Time) {
	t.Helper()
	_, err := f.store.ClaimRecoveryAttempt(store.RecoveryAttemptClaim{
		EnvironmentID: startTestEnvID, ServerID: startTestServerID, OperationID: operationID,
		At: at, Policy: recoverTestProfile().Budget,
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestServerRecoverPlanRefusesSpentBudget refuses to plan a recovery while
// the cooldown after the last attempt is active, or after the window's
// attempts are spent. Nothing is accepted or called.
func TestServerRecoverPlanRefusesSpentBudget(t *testing.T) {
	now := time.Now().UTC()
	tests := []struct {
		name    string
		earlier []time.Time
		message string
	}{
		{"cooldown active", []time.Time{now.Add(-5 * time.Minute)},
			"server.recover refused: recovery cooldown is active for this server"},
		{"attempts exhausted", []time.Time{now.Add(-50 * time.Minute), now.Add(-30 * time.Minute)},
			"server.recover refused: recovery attempt budget is exhausted for this server"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newRecoverFixture(t)
			for i, at := range test.earlier {
				claimEarlierRecovery(t, f, "earlier-"+string(rune('a'+i)), at)
			}
			_, err := f.workflow.BuildPlan(context.Background(), f.operation)
			if err == nil || err.Error() != test.message {
				t.Fatalf("plan error = %v, want %q", err, test.message)
			}
			if !errors.Is(err, store.ErrRecoveryCooldown) && !errors.Is(err, store.ErrRecoveryBudgetExhausted) {
				t.Fatalf("plan error %v does not wrap a budget error", err)
			}
			if calls := f.log.snapshot(); len(calls) != 0 {
				t.Fatalf("adapter calls = %v, want none", calls)
			}
		})
	}
}

// TestServerRecoverPlanAllowsAttemptAfterCooldown plans a recovery once the
// cooldown has passed and the window still has an attempt.
func TestServerRecoverPlanAllowsAttemptAfterCooldown(t *testing.T) {
	f := newRecoverFixture(t)
	claimEarlierRecovery(t, f, "earlier-a", time.Now().UTC().Add(-20*time.Minute))
	if settled := f.run(t); settled.Record.Status != protocolstate.OperationSucceeded {
		t.Fatalf("status = %s, error = %s", settled.Record.Status, settled.Record.Error)
	}
	attempts, err := f.store.RecoveryAttempts(startTestEnvID, startTestServerID)
	if err != nil || len(attempts) != 2 {
		t.Fatalf("recovery attempts = %#v, %v; want two", attempts, err)
	}
}

// TestServerRecoverDispatchGuardRefusesBudgetSpentAfterAcceptance spends
// the budget between acceptance and the drain: the guard refuses the drain,
// the operation fails and nothing is mutated.
func TestServerRecoverDispatchGuardRefusesBudgetSpentAfterAcceptance(t *testing.T) {
	f := newRecoverFixture(t)
	accepted := f.accept(t)
	claimEarlierRecovery(t, f, "concurrent-recover", time.Now().UTC())
	settled, err := f.engine(t, f.store, f.workflow).Run(context.Background(), accepted.Record.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	code, message := operationError(t, settled.Record.Error)
	if settled.Record.Status != protocolstate.OperationFailed || code != "core.workflow.dispatch_guard_failed" ||
		message != "A controller safety check failed immediately before adapter dispatch." {
		t.Fatalf("status/code/message = %s/%s/%q", settled.Record.Status, code, message)
	}
	for _, capability := range []string{"integration.proxy.backend.drain", "game.save.request", "execution.unit.restart"} {
		if got := f.log.count(capability); got != 0 {
			t.Fatalf("%s calls = %d after the guard refused", capability, got)
		}
	}
	f.requireNotRegistered(t)
	f.requireNoHostingMutation(t)
}

// TestServerRecoverBudgetGuardErrors pins the guard's own refusals: a
// server that opted out after acceptance and a spent budget.
func TestServerRecoverBudgetGuardErrors(t *testing.T) {
	f := newRecoverFixture(t)
	planned, err := f.workflow.BuildPlan(context.Background(), f.operation)
	if err != nil {
		t.Fatal(err)
	}
	f.operation.Steps = planned
	step := store.OperationStep{StepID: recoverDrainStep}
	if err := f.workflow.BeforeAdapterDispatch(context.Background(), f.operation, store.OperationStep{StepID: recoverSaveStep}); err != nil {
		t.Fatalf("guard on a non-drain step = %v", err)
	}
	var nilWorkflow *ServerRecoverWorkflow
	if err := nilWorkflow.BeforeAdapterDispatch(context.Background(), f.operation, step); err == nil ||
		err.Error() != "server.recover budget claim requires a workflow and context" {
		t.Fatalf("nil workflow guard = %v", err)
	}
	claimEarlierRecovery(t, f, "earlier-a", time.Now().UTC())
	err = f.workflow.BeforeAdapterDispatch(context.Background(), f.operation, step)
	if err == nil || err.Error() != "claim recovery attempt: recovery cooldown is active for this server" {
		t.Fatalf("spent budget guard = %v", err)
	}
	f.profiles.err = ErrRecoveryNotConfigured
	err = f.workflow.BeforeAdapterDispatch(context.Background(), f.operation, step)
	if err == nil || err.Error() != "resolve trusted server recover profile: server.recover is opt-in and no recovery profile is configured for this server" {
		t.Fatalf("opted-out guard = %v", err)
	}
}
