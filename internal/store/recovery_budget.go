package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	bolt "go.etcd.io/bbolt"
)

// This file persists the retry and cooldown budget of opt-in in-place
// server recovery. Each logical server keeps a bounded ledger of the
// recovery operations that claimed an attempt. A claim is idempotent per
// operation, so a controller restart never spends a second attempt for the
// same durable operation.

const recoveryAttemptsBucketName = "recovery_attempts"

var recoveryAttemptsBucket = []byte(recoveryAttemptsBucketName)

// maxRecoveryAttemptsRetained bounds one server's ledger. A budget allows
// at most 10 attempts per window, so older entries are never needed.
const maxRecoveryAttemptsRetained = 10

var (
	// ErrRecoveryCooldown means the server's last recovery attempt is
	// younger than the policy cooldown.
	ErrRecoveryCooldown = errors.New("recovery cooldown is active for this server")
	// ErrRecoveryBudgetExhausted means the server already used every
	// recovery attempt the policy allows in its window.
	ErrRecoveryBudgetExhausted = errors.New("recovery attempt budget is exhausted for this server")
	// ErrRecoveryBudgetInvalid means the claim or its policy is malformed.
	ErrRecoveryBudgetInvalid = errors.New("recovery budget claim is invalid")
)

// RecoveryBudgetPolicy bounds automatic in-place recovery of one server: at
// most MaxAttempts attempts in any Window, and at least Cooldown between two
// attempts.
type RecoveryBudgetPolicy struct {
	MaxAttempts int
	Window      time.Duration
	Cooldown    time.Duration
}

// Valid reports whether the policy allows 1..10 attempts in a positive
// window of at most a week, with a cooldown no longer than the window.
func (p RecoveryBudgetPolicy) Valid() bool {
	attemptsBounded := p.MaxAttempts >= 1 && p.MaxAttempts <= maxRecoveryAttemptsRetained
	windowBounded := p.Window > 0 && p.Window <= 7*24*time.Hour
	return attemptsBounded && windowBounded && p.Cooldown >= 0 && p.Cooldown <= p.Window
}

// RecoveryAttempt is one recovery operation that claimed an attempt.
type RecoveryAttempt struct {
	OperationID string    `json:"operation_id"`
	ClaimedAt   time.Time `json:"claimed_at"`
}

// RecoveryAttemptClaim asks to spend one attempt of a server's budget for
// one operation at time At.
type RecoveryAttemptClaim struct {
	EnvironmentID string
	ServerID      string
	OperationID   string
	At            time.Time
	Policy        RecoveryBudgetPolicy
}

func (c RecoveryAttemptClaim) valid() bool {
	identified := c.EnvironmentID != "" && c.ServerID != "" && c.OperationID != ""
	return identified && len(c.OperationID) <= 200 && !c.At.IsZero() && c.Policy.Valid()
}

// CheckRecoveryBudget reports whether operationID may spend an attempt at
// now under policy, given the server's recorded attempts. An operation that
// already holds an attempt is always allowed, so a claim is idempotent.
func CheckRecoveryBudget(attempts []RecoveryAttempt, policy RecoveryBudgetPolicy, operationID string, now time.Time) error {
	if !policy.Valid() {
		return ErrRecoveryBudgetInvalid
	}
	if holdsRecoveryAttempt(attempts, operationID) {
		return nil
	}
	recent := 0
	for _, attempt := range attempts {
		if attempt.ClaimedAt.Add(policy.Cooldown).After(now) {
			return ErrRecoveryCooldown
		}
		if attempt.ClaimedAt.Add(policy.Window).After(now) {
			recent++
		}
	}
	if recent >= policy.MaxAttempts {
		return ErrRecoveryBudgetExhausted
	}
	return nil
}

// RecoveryAttempts returns the recorded recovery attempts of one server,
// oldest first. A server without attempts returns an empty list.
func (s *BoltStore) RecoveryAttempts(environmentID, serverID string) ([]RecoveryAttempt, error) {
	if environmentID == "" || serverID == "" {
		return nil, ErrRecoveryBudgetInvalid
	}
	var attempts []RecoveryAttempt
	err := s.db.View(func(tx *bolt.Tx) error {
		var err error
		attempts, err = readRecoveryAttempts(tx.Bucket(recoveryAttemptsBucket), logicalServerKey(environmentID, serverID))
		return err
	})
	if err != nil {
		return nil, err
	}
	return attempts, nil
}

// ClaimRecoveryAttempt spends one attempt of the server's budget for the
// claim's operation, in one transaction. A repeated claim by the same
// operation succeeds without spending another attempt. A claim refused by
// the cooldown or the budget records nothing.
func (s *BoltStore) ClaimRecoveryAttempt(claim RecoveryAttemptClaim) ([]RecoveryAttempt, error) {
	if !claim.valid() {
		return nil, ErrRecoveryBudgetInvalid
	}
	var result []RecoveryAttempt
	err := s.db.Update(func(tx *bolt.Tx) error {
		bucket, err := tx.CreateBucketIfNotExists(recoveryAttemptsBucket)
		if err != nil {
			return err
		}
		key := logicalServerKey(claim.EnvironmentID, claim.ServerID)
		attempts, err := readRecoveryAttempts(bucket, key)
		if err != nil {
			return err
		}
		if err := CheckRecoveryBudget(attempts, claim.Policy, claim.OperationID, claim.At); err != nil {
			return err
		}
		result = appendRecoveryAttempt(attempts, RecoveryAttempt{OperationID: claim.OperationID, ClaimedAt: claim.At.UTC()})
		return writeRecoveryAttempts(bucket, key, result)
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// appendRecoveryAttempt adds attempt unless its operation already holds
// one, keeping at most maxRecoveryAttemptsRetained newest entries.
func appendRecoveryAttempt(attempts []RecoveryAttempt, attempt RecoveryAttempt) []RecoveryAttempt {
	if holdsRecoveryAttempt(attempts, attempt.OperationID) {
		return attempts
	}
	attempts = append(attempts, attempt)
	if len(attempts) > maxRecoveryAttemptsRetained {
		attempts = attempts[len(attempts)-maxRecoveryAttemptsRetained:]
	}
	return attempts
}

// holdsRecoveryAttempt reports whether operationID already claimed one of
// attempts.
func holdsRecoveryAttempt(attempts []RecoveryAttempt, operationID string) bool {
	for _, attempt := range attempts {
		if attempt.OperationID == operationID {
			return true
		}
	}
	return false
}

func readRecoveryAttempts(bucket *bolt.Bucket, key []byte) ([]RecoveryAttempt, error) {
	if bucket == nil {
		return []RecoveryAttempt{}, nil
	}
	value := bucket.Get(key)
	if value == nil {
		return []RecoveryAttempt{}, nil
	}
	var attempts []RecoveryAttempt
	if err := json.Unmarshal(value, &attempts); err != nil {
		return nil, fmt.Errorf("%w: decode recovery attempts: %v", ErrCorruptStore, err)
	}
	return attempts, nil
}

func writeRecoveryAttempts(bucket *bolt.Bucket, key []byte, attempts []RecoveryAttempt) error {
	encoded, err := json.Marshal(attempts)
	if err != nil {
		return err
	}
	return bucket.Put(key, encoded)
}
