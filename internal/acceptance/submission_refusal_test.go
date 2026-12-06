package acceptance

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// submission is one Accept call and the service parts it runs against.
type submission struct {
	ctx       context.Context
	actor     string
	key       string
	record    store.OperationRecord
	validator RequestValidator
	planner   OperationPlanner
	locks     LockPolicy
}

type refusingValidator struct{ err error }

func (v refusingValidator) ValidateOperationRequest(context.Context, store.OperationRecord) error {
	return v.err
}

type lockPolicyFunc func(store.OperationRecord) ([]string, error)

func (f lockPolicyFunc) LockScopes(record store.OperationRecord) ([]string, error) {
	return f(record)
}

func failingPlanner(err error) OperationPlanner {
	return OperationPlanFunc(func(context.Context, store.OperationRecord) ([]store.OperationStep, error) {
		return nil, err
	})
}

// cancelWhileLocking cancels the submission's context while lock scopes are
// resolved, after planning and authorization have already succeeded.
func cancelWhileLocking(s *submission) {
	ctx, cancel := context.WithCancel(context.Background())
	s.ctx = ctx
	s.locks = lockPolicyFunc(func(record store.OperationRecord) ([]string, error) {
		cancel()
		return LogicalServerLockPolicy{}.LockScopes(record)
	})
}

// Each submission below is refused before anything is stored: no operation,
// no lock, no replay, and the exact error the caller sees.
func TestAcceptRefusesSubmissionsBeforeStoringAnything(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	schemaErr := errors.New("schema refused the request")
	planErr := errors.New("planner could not resolve the server")
	lockErr := errors.New("lock scope is unknown")
	cases := []struct {
		name   string
		change func(*submission)
		want   string
		is     error
	}{
		{"missing context", func(s *submission) { s.ctx = nil }, "context is required", nil},
		{"anonymous actor", func(s *submission) { s.actor = "" }, "operation was not authorized", ErrUnauthorized},
		{"cancelled before admission", func(s *submission) { s.ctx = cancelled }, "context canceled", context.Canceled},
		{"missing idempotency key", func(s *submission) { s.key = "" }, "Idempotency-Key is required", nil},
		{"schema refusal", func(s *submission) { s.validator = refusingValidator{schemaErr} },
			"invalid operation request: validate operation request: schema refused the request", schemaErr},
		{"duplicate parameter name", func(s *submission) {
			s.record.RequestSnapshot.Parameters = json.RawMessage(`{"plan":"small","plan":"large"}`)
		}, "invalid operation request: request parameters are not valid protocol JSON: duplicate JSON object property: \"plan\"", ErrInvalidRequest},
		{"planning failure", func(s *submission) { s.planner = failingPlanner(planErr) },
			"build trusted operation plan: planner could not resolve the server", planErr},
		{"lock scope failure", func(s *submission) {
			s.locks = lockPolicyFunc(func(store.OperationRecord) ([]string, error) { return nil, lockErr })
		}, "resolve resource locks: lock scope is unknown", lockErr},
		{"cancelled while locking", cancelWhileLocking, "context canceled", context.Canceled},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, _ := openStore(t)
			newTestService(t, db, defaultKeyring(t))
			s := submission{ctx: context.Background(), actor: "operator", key: "refusal-key", record: testOperation(),
				validator: allowValidator{}, planner: testPlanner(), locks: LogicalServerLockPolicy{}}
			tc.change(&s)
			got, replayed, err := s.accept(t, db)
			if err == nil || err.Error() != tc.want || replayed || got.Record.OperationID != "" {
				t.Fatalf("Accept returned operation %q, replayed=%v, err=%v; want error %q", got.Record.OperationID, replayed, err, tc.want)
			}
			if tc.is != nil && !errors.Is(err, tc.is) {
				t.Fatalf("Accept error %v does not wrap %v", err, tc.is)
			}
			expectStored(t, db, 0, 0, tc.name)
		})
	}
}

func (s submission) accept(t *testing.T, db *store.BoltStore) (store.StoredOperation, bool, error) {
	t.Helper()
	service, err := NewService(db, s.validator, allowAuthorizer{}, s.locks, s.planner, defaultKeyring(t))
	if err != nil {
		t.Fatal(err)
	}
	return service.Accept(s.ctx, s.actor, s.key, s.record)
}
