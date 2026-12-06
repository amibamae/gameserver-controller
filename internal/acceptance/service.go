package acceptance

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/gowebpki/jcs"

	"github.com/amibamae/gameserver-controller/internal/store"
)

var (
	ErrUnauthorized        = errors.New("operation was not authorized")
	ErrFingerprintMismatch = errors.New("supplied request fingerprint does not match validated parameters")
	ErrCallerSuppliedPlan  = errors.New("adapter execution plans are controller-owned")
	ErrInvalidPlan         = errors.New("controller produced an invalid operation plan")
	// ErrInvalidRequest wraps every rejection of the request itself, so
	// callers can report it as a client error.
	ErrInvalidRequest = errors.New("invalid operation request")
)

type OperationStore interface {
	LookupOperationReplay(actor string, proof store.IdempotencyProof) (store.StoredOperation, bool, error)
	AcceptOperation(record store.OperationRecord, proof store.IdempotencyProof, lockScopes []string) (store.StoredOperation, bool, error)
}

type RequestValidator interface {
	ValidateOperationRequest(context.Context, store.OperationRecord) error
}

type Authorizer interface {
	// AuthorizeTarget checks actor access to the operation and target without
	// resolved steps. It runs before the planner can inspect target state.
	AuthorizeTarget(context.Context, string, store.OperationRecord) error
	AuthorizeOperation(context.Context, string, store.OperationRecord) error
}

type LockPolicy interface {
	LockScopes(store.OperationRecord) ([]string, error)
}

// OperationPlanner resolves a validated request into immutable adapter steps
// using trusted configuration and catalog data. Client-supplied steps are
// never accepted as a plan.
type OperationPlanner interface {
	BuildPlan(context.Context, store.OperationRecord) ([]store.OperationStep, error)
}

type OperationPlanFunc func(context.Context, store.OperationRecord) ([]store.OperationStep, error)

func (f OperationPlanFunc) BuildPlan(ctx context.Context, record store.OperationRecord) ([]store.OperationStep, error) {
	if f == nil {
		return nil, errors.New("operation planner function is nil")
	}
	return f(ctx, record)
}

type Service struct {
	store      OperationStore
	validator  RequestValidator
	authorizer Authorizer
	locks      LockPolicy
	planner    OperationPlanner
	keyring    *Keyring
}

func NewService(operationStore OperationStore, validator RequestValidator, authorizer Authorizer, locks LockPolicy, planner OperationPlanner, keyring *Keyring) (*Service, error) {
	if operationStore == nil || validator == nil || authorizer == nil || locks == nil || planner == nil || keyring == nil {
		return nil, errors.New("operation store, request validator, authorizer, lock policy, operation planner, and idempotency keyring are required")
	}
	return &Service{store: operationStore, validator: validator, authorizer: authorizer, locks: locks, planner: planner, keyring: keyring}, nil
}

// Accept validates and authorizes the target before asking the injected
// controller planner to build its immutable step plan. It authorizes that exact
// plan, binds idempotency to the
// authenticated actor and canonical request, then atomically stores the
// operation and resource reservations before any worker can dispatch it.
func (s *Service) Accept(ctx context.Context, authenticatedActorID, idempotencyKey string, record store.OperationRecord) (store.StoredOperation, bool, error) {
	if err := s.prepareRequest(ctx, authenticatedActorID, idempotencyKey, &record); err != nil {
		return store.StoredOperation{}, false, err
	}
	proof, err := s.requestProof(record)
	if err != nil {
		return store.StoredOperation{}, false, err
	}
	if prior, found, err := s.authorizedReplay(ctx, record, proof); found || err != nil {
		return prior, found, err
	}
	return s.planAndAccept(ctx, record, proof)
}

func (s *Service) prepareRequest(ctx context.Context, authenticatedActorID, idempotencyKey string, record *store.OperationRecord) error {
	if err := validateSubmission(ctx, authenticatedActorID, idempotencyKey, len(record.Steps)); err != nil {
		return err
	}
	operationID, err := NewOperationID()
	if err != nil {
		return fmt.Errorf("create operation ID: %w", err)
	}
	record.OperationID = operationID
	record.ActorID = authenticatedActorID
	record.IdempotencyKey = idempotencyKey
	record.Target, err = canonicalTarget(record.Target)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidRequest, err)
	}
	if err := s.validator.ValidateOperationRequest(ctx, *record); err != nil {
		return fmt.Errorf("%w: validate operation request: %w", ErrInvalidRequest, err)
	}
	fingerprint, err := RequestFingerprint(record.RequestSnapshot.Parameters)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidRequest, err)
	}
	if record.RequestFingerprint != "" && record.RequestFingerprint != fingerprint {
		return fmt.Errorf("%w: %w", ErrInvalidRequest, ErrFingerprintMismatch)
	}
	record.RequestFingerprint = fingerprint
	if err := s.authorizer.AuthorizeTarget(ctx, authenticatedActorID, *record); err != nil {
		return fmt.Errorf("authorize target: %w", err)
	}
	return nil
}

func validateSubmission(ctx context.Context, actorID, idempotencyKey string, suppliedSteps int) error {
	if ctx == nil {
		return errors.New("context is required")
	}
	if actorID == "" {
		return ErrUnauthorized
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if idempotencyKey == "" {
		return errors.New("Idempotency-Key is required")
	}
	if suppliedSteps != 0 {
		return ErrCallerSuppliedPlan
	}
	return nil
}

func (s *Service) planAndAccept(ctx context.Context, record store.OperationRecord, proof store.IdempotencyProof) (store.StoredOperation, bool, error) {
	steps, err := s.planner.BuildPlan(ctx, record)
	if err != nil {
		// Another submit may have completed while this planner read changed lifecycle state.
		if prior, found, lookupErr := s.authorizedReplay(ctx, record, proof); found || lookupErr != nil {
			return prior, found, lookupErr
		}
		return store.StoredOperation{}, false, fmt.Errorf("build trusted operation plan: %w", err)
	}
	if err := validateTrustedPlan(record.OperationType, len(steps)); err != nil {
		return store.StoredOperation{}, false, err
	}
	record.Steps = append([]store.OperationStep(nil), steps...)
	if err := s.authorizer.AuthorizeOperation(ctx, record.ActorID, record); err != nil {
		return store.StoredOperation{}, false, fmt.Errorf("authorize operation: %w", err)
	}
	scopes, err := s.locks.LockScopes(record)
	if err != nil {
		return store.StoredOperation{}, false, fmt.Errorf("resolve resource locks: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return store.StoredOperation{}, false, err
	}
	accepted, replayed, err := s.store.AcceptOperation(record, proof, scopes)
	if err != nil {
		return store.StoredOperation{}, false, err
	}
	return accepted, replayed, nil
}

func validateTrustedPlan(operationType string, stepCount int) error {
	if operationType == "server.define" {
		if stepCount != 0 {
			return fmt.Errorf("%w: server.define must not dispatch adapter steps", ErrInvalidPlan)
		}
		return nil
	}
	if strings.HasPrefix(operationType, "server.") && stepCount == 0 {
		return fmt.Errorf("%w: mutating server operation has no steps", ErrInvalidPlan)
	}
	return nil
}

func NewOperationID() (string, error) {
	value := make([]byte, 16)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return hex.EncodeToString(value), nil
}

func requestBinding(record store.OperationRecord) ([]byte, error) {
	value := struct {
		OperationType      string                  `json:"operation_type"`
		Target             store.OperationTarget   `json:"target"`
		RequestFingerprint string                  `json:"request_fingerprint"`
		SecretRefs         []store.SecretReference `json:"secret_refs,omitempty"`
	}{
		OperationType:      record.OperationType,
		Target:             record.Target,
		RequestFingerprint: record.RequestFingerprint,
		SecretRefs:         record.RequestSnapshot.SecretRefs,
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode idempotency request binding: %w", err)
	}
	canonical, err := jcs.Transform(encoded)
	if err != nil {
		return nil, fmt.Errorf("canonicalize idempotency request binding: %w", err)
	}
	return canonical, nil
}

func canonicalTarget(target store.OperationTarget) (store.OperationTarget, error) {
	encoded, err := json.Marshal(target)
	if err != nil {
		return store.OperationTarget{}, fmt.Errorf("encode operation target: %w", err)
	}
	canonical, err := jcs.Transform(encoded)
	if err != nil {
		return store.OperationTarget{}, fmt.Errorf("canonicalize operation target: %w", err)
	}
	var normalized store.OperationTarget
	if err := json.Unmarshal(canonical, &normalized); err != nil {
		return store.OperationTarget{}, fmt.Errorf("decode canonical operation target: %w", err)
	}
	return normalized, nil
}

// LogicalServerLockPolicy serializes all standard server lifecycle operations
// on the same environment-scoped server record.
type LogicalServerLockPolicy struct{}

func (LogicalServerLockPolicy) LockScopes(record store.OperationRecord) ([]string, error) {
	if strings.HasPrefix(record.OperationType, "server.") {
		return []string{LogicalServerLockScope(record.Target.EnvironmentID, record.Target.ServerID)}, nil
	}
	return nil, nil
}

func LogicalServerLockScope(environmentID, serverID string) string {
	return store.LogicalServerLockScope(environmentID, serverID)
}
