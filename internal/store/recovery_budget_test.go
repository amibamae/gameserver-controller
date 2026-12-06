package store

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

var testRecoveryPolicy = RecoveryBudgetPolicy{MaxAttempts: 2, Window: time.Hour, Cooldown: 10 * time.Minute}

func recoveryClaim(operationID string, at time.Time) RecoveryAttemptClaim {
	return RecoveryAttemptClaim{EnvironmentID: "staging", ServerID: "paper-1", OperationID: operationID, At: at, Policy: testRecoveryPolicy}
}

func TestRecoveryBudgetClaimIsIdempotentPerOperationAndSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "controller.db")
	boltStore, err := OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	if _, err := boltStore.ClaimRecoveryAttempt(recoveryClaim("recover-1", start)); err != nil {
		t.Fatal(err)
	}
	again, err := boltStore.ClaimRecoveryAttempt(recoveryClaim("recover-1", start.Add(time.Minute)))
	if err != nil || len(again) != 1 || !again[0].ClaimedAt.Equal(start) {
		t.Fatalf("repeated claim = %#v, %v; want the original single attempt", again, err)
	}
	if err := boltStore.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	attempts, err := reopened.RecoveryAttempts("staging", "paper-1")
	if err != nil || len(attempts) != 1 || attempts[0].OperationID != "recover-1" {
		t.Fatalf("attempts after reopen = %#v, %v", attempts, err)
	}
}

func TestRecoveryBudgetRefusesCooldownAndExhaustedBudget(t *testing.T) {
	boltStore := openTestStore(t)
	start := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	if _, err := boltStore.ClaimRecoveryAttempt(recoveryClaim("recover-1", start)); err != nil {
		t.Fatal(err)
	}
	_, err := boltStore.ClaimRecoveryAttempt(recoveryClaim("recover-2", start.Add(5*time.Minute)))
	if !errors.Is(err, ErrRecoveryCooldown) || err.Error() != "recovery cooldown is active for this server" {
		t.Fatalf("claim inside cooldown = %v", err)
	}
	if _, err := boltStore.ClaimRecoveryAttempt(recoveryClaim("recover-2", start.Add(11*time.Minute))); err != nil {
		t.Fatal(err)
	}
	_, err = boltStore.ClaimRecoveryAttempt(recoveryClaim("recover-3", start.Add(30*time.Minute)))
	if !errors.Is(err, ErrRecoveryBudgetExhausted) || err.Error() != "recovery attempt budget is exhausted for this server" {
		t.Fatalf("claim beyond budget = %v", err)
	}
	attempts, err := boltStore.RecoveryAttempts("staging", "paper-1")
	if err != nil || len(attempts) != 2 {
		t.Fatalf("refused claims must record nothing: %#v, %v", attempts, err)
	}
	if _, err := boltStore.ClaimRecoveryAttempt(recoveryClaim("recover-3", start.Add(61*time.Minute))); err != nil {
		t.Fatalf("claim after the window = %v", err)
	}
}

func TestRecoveryBudgetRejectsInvalidClaimsAndPolicies(t *testing.T) {
	boltStore := openTestStore(t)
	now := time.Now().UTC()
	invalid := []RecoveryAttemptClaim{
		{ServerID: "paper-1", OperationID: "op", At: now, Policy: testRecoveryPolicy},
		{EnvironmentID: "staging", ServerID: "paper-1", OperationID: "op", Policy: testRecoveryPolicy},
		{EnvironmentID: "staging", ServerID: "paper-1", OperationID: "op", At: now, Policy: RecoveryBudgetPolicy{MaxAttempts: 11, Window: time.Hour}},
		{EnvironmentID: "staging", ServerID: "paper-1", OperationID: "op", At: now, Policy: RecoveryBudgetPolicy{MaxAttempts: 1, Window: time.Minute, Cooldown: time.Hour}},
		{EnvironmentID: "staging", ServerID: "paper-1", OperationID: "op", At: now, Policy: RecoveryBudgetPolicy{MaxAttempts: 1}},
	}
	for i, claim := range invalid {
		if _, err := boltStore.ClaimRecoveryAttempt(claim); !errors.Is(err, ErrRecoveryBudgetInvalid) || err.Error() != "recovery budget claim is invalid" {
			t.Errorf("invalid claim %d = %v", i, err)
		}
	}
	if _, err := boltStore.RecoveryAttempts("", "paper-1"); !errors.Is(err, ErrRecoveryBudgetInvalid) {
		t.Fatalf("unnamed server read = %v", err)
	}
	if err := CheckRecoveryBudget(nil, RecoveryBudgetPolicy{}, "op", now); !errors.Is(err, ErrRecoveryBudgetInvalid) {
		t.Fatalf("invalid policy check = %v", err)
	}
	attempts, err := boltStore.RecoveryAttempts("staging", "never-recovered")
	if err != nil || len(attempts) != 0 {
		t.Fatalf("unrecorded server attempts = %#v, %v", attempts, err)
	}
}

func TestRecoveryBudgetLedgerKeepsOnlyTheNewestAttempts(t *testing.T) {
	attempts := []RecoveryAttempt{}
	start := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	for i := 0; i < maxRecoveryAttemptsRetained+3; i++ {
		attempts = appendRecoveryAttempt(attempts, RecoveryAttempt{OperationID: string(rune('a' + i)), ClaimedAt: start.Add(time.Duration(i) * time.Hour)})
	}
	if len(attempts) != maxRecoveryAttemptsRetained || attempts[0].OperationID != "d" {
		t.Fatalf("retained ledger = %#v", attempts)
	}
}

func TestRecoveryAttemptsRejectsCorruptLedger(t *testing.T) {
	boltStore, err := OpenBolt(filepath.Join(t.TempDir(), "controller.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = boltStore.Close() })
	err = boltStore.db.Update(func(tx *bolt.Tx) error {
		bucket, err := tx.CreateBucketIfNotExists(recoveryAttemptsBucket)
		if err != nil {
			return err
		}
		return bucket.Put(logicalServerKey("staging", "paper-1"), []byte("{not json"))
	})
	if err != nil {
		t.Fatal(err)
	}
	const want = "corrupt operation store: decode recovery attempts: invalid character 'n' looking for beginning of object key string"
	if _, err := boltStore.RecoveryAttempts("staging", "paper-1"); !errors.Is(err, ErrCorruptStore) || err.Error() != want {
		t.Fatalf("read corrupt ledger = %v", err)
	}
	if _, err := boltStore.ClaimRecoveryAttempt(recoveryClaim("recover-1", time.Now().UTC())); !errors.Is(err, ErrCorruptStore) {
		t.Fatalf("claim on corrupt ledger = %v", err)
	}
}
