package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// server.recover restarts a running game runtime in place on its existing
// instance. It is opt-in: a server without a trusted recovery profile is
// refused. The plan drains the proxy backend before any other mutation,
// requires a confirmed same-operation game save before a graceful restart,
// binds readiness to the new runtime incarnation, and re-registers the
// backend only after that readiness. It never creates, destroys or replaces
// an instance and never force-stops a runtime.
const (
	recoverInspectInstanceStep = "inspect-instance"
	recoverHealthStep          = "check-health"
	recoverInspectRuntimeStep  = "inspect-runtime"
	recoverDrainStep           = "drain-backend"
	recoverSaveStep            = "save-game"
	recoverRestartStep         = "restart-runtime"
	recoverVerifyRuntimeStep   = "verify-runtime"
	recoverReadinessStep       = "check-readiness"
	recoverRegisterStep        = "register-backend"
)

// ErrRecoveryNotConfigured is returned by a recovery-profile resolver for a
// server that has not opted in to automatic recovery.
var ErrRecoveryNotConfigured = errors.New("server.recover is opt-in and no recovery profile is configured for this server")

// ServerRecoverProfile is the trusted, controller-owned recovery policy of
// one server. Client parameters cannot choose any of it.
type ServerRecoverProfile struct {
	GameAdapterID       string
	ExecutionAdapterID  string
	ProxyAdapterID      string
	GameReleaseID       string
	UnitRef             json.RawMessage
	BackendID           string
	HealthCheckIDs      []string
	ReadinessCheckSetID string
	RequiredChecks      []ReadinessRequirement
	GracePeriodSeconds  int64
	Budget              store.RecoveryBudgetPolicy
}

// startProfile is the part of the recovery profile that a start profile
// also holds, so the shared release and readiness checks apply.
func (p ServerRecoverProfile) startProfile() ServerStartProfile {
	return ServerStartProfile{
		GameReleaseID: p.GameReleaseID, UnitRef: p.UnitRef,
		ReadinessCheckSetID: p.ReadinessCheckSetID, RequiredChecks: p.RequiredChecks,
	}
}

// ServerRecoverProfileResolver resolves a server's trusted recovery profile.
// It returns ErrRecoveryNotConfigured for a server that has not opted in.
type ServerRecoverProfileResolver interface {
	ResolveServerRecover(context.Context, store.LogicalServer) (ServerRecoverProfile, error)
}

// RecoveryBudgetStore persists each server's recovery attempts. The Bolt
// operation store implements it.
type RecoveryBudgetStore interface {
	RecoveryAttempts(environmentID, serverID string) ([]store.RecoveryAttempt, error)
	ClaimRecoveryAttempt(store.RecoveryAttemptClaim) ([]store.RecoveryAttempt, error)
}

// ServerRecoverConfig holds the dependencies of the server.recover
// workflow. Now is optional and defaults to the system clock.
type ServerRecoverConfig struct {
	Servers      store.LifecycleOperationStore
	Adapters     adapterRuntime
	Schemas      schemaRuntime
	Profiles     ServerRecoverProfileResolver
	Budget       RecoveryBudgetStore
	AssertionTTL time.Duration
	Now          func() time.Time
}

// ServerRecoverWorkflow is the trusted planner and durable definition of
// server.recover. It is not registered by the controller runtime yet.
type ServerRecoverWorkflow struct {
	servers  store.LifecycleOperationStore
	adapters adapterRuntime
	schemas  schemaRuntime
	profiles ServerRecoverProfileResolver
	budget   RecoveryBudgetStore
	ttl      time.Duration
	now      func() time.Time
}

var _ interface {
	BuildPlan(context.Context, store.OperationRecord) ([]store.OperationStep, error)
	Definition
	LifecycleProjector
	CompletionValidator
	PreconditionFailureHandler
	DispatchGuard
} = (*ServerRecoverWorkflow)(nil)

// NewServerRecoverWorkflow checks every dependency before the assertion TTL.
func NewServerRecoverWorkflow(config ServerRecoverConfig) (*ServerRecoverWorkflow, error) {
	if recoverConfigIncomplete(config) {
		return nil, errors.New("lifecycle store, adapter registry, schemas, trusted recovery-profile resolver, and recovery budget store are required")
	}
	if config.AssertionTTL <= 0 || config.AssertionTTL > maxReadinessAssertionTTL {
		return nil, errors.New("readiness assertion TTL must be in the range 1ns..15m")
	}
	now := config.Now
	if now == nil {
		now = time.Now
	}
	return &ServerRecoverWorkflow{
		servers: config.Servers, adapters: config.Adapters, schemas: config.Schemas,
		profiles: config.Profiles, budget: config.Budget, ttl: config.AssertionTTL, now: now,
	}, nil
}

func recoverConfigIncomplete(config ServerRecoverConfig) bool {
	if !lifecycleRuntimeReady(config.Servers, config.Adapters, config.Schemas) {
		return true
	}
	return config.Profiles == nil || config.Budget == nil
}

// planSchemas returns the schemas when w holds every dependency planning
// needs, and nil otherwise, which checkPlanRequest refuses.
func (w *ServerRecoverWorkflow) planSchemas() schemaRuntime {
	if w == nil || w.profiles == nil || w.budget == nil || !lifecycleRuntimeReady(w.servers, w.adapters, w.schemas) {
		return nil
	}
	return w.schemas
}

// clock returns the current UTC time.
func (w *ServerRecoverWorkflow) clock() time.Time {
	return w.now().UTC()
}

type serverRecoverParameters struct {
	ExpectedInstance json.RawMessage `json:"expected_instance_ref"`
}
