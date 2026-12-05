package workflow

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// TestServerRecoverPlanRefusesUntrustedOrUnsafeRequests pins every plan
// refusal: recovery is opt-in, the profile must be complete and bounded,
// and the request must name the server's current instance.
func TestServerRecoverPlanRefusesUntrustedOrUnsafeRequests(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*testing.T, *recoverFixture)
		message string
	}{
		{"no recovery profile", func(_ *testing.T, f *recoverFixture) { f.profiles.err = ErrRecoveryNotConfigured },
			"resolve trusted server recover profile: server.recover is opt-in and no recovery profile is configured for this server"},
		{"profile names another game adapter", func(_ *testing.T, f *recoverFixture) { f.profiles.profile.GameAdapterID = "game.other" },
			"trusted recovery profile must name the server's configured game and execution adapters"},
		{"profile without proxy backend", func(_ *testing.T, f *recoverFixture) { f.profiles.profile.BackendID = "" },
			"trusted recovery profile must name a proxy adapter and backend"},
		{"profile without health checks", func(_ *testing.T, f *recoverFixture) { f.profiles.profile.HealthCheckIDs = nil },
			"trusted recovery profile must select 1 to 64 distinct health checks"},
		{"profile with duplicate health checks", func(_ *testing.T, f *recoverFixture) {
			f.profiles.profile.HealthCheckIDs = []string{recoverTestHealthID, recoverTestHealthID}
		}, "trusted recovery profile must select 1 to 64 distinct health checks"},
		{"profile grace too long", func(_ *testing.T, f *recoverFixture) { f.profiles.profile.GracePeriodSeconds = 3601 },
			"trusted recovery profile grace period must be between 1 and 3600 seconds"},
		{"profile without budget", func(_ *testing.T, f *recoverFixture) { f.profiles.profile.Budget = store.RecoveryBudgetPolicy{} },
			"trusted recovery profile must declare a retry budget of 1 to 10 attempts in a positive window of at most 7 days, with a cooldown no longer than the window"},
		{"cooldown longer than window", func(_ *testing.T, f *recoverFixture) {
			f.profiles.profile.Budget = store.RecoveryBudgetPolicy{MaxAttempts: 1, Window: time.Minute, Cooldown: time.Hour}
		}, "trusted recovery profile must declare a retry budget of 1 to 10 attempts in a positive window of at most 7 days, with a cooldown no longer than the window"},
		{"parameters not an object", func(_ *testing.T, f *recoverFixture) {
			f.operation.RequestSnapshot.Parameters = json.RawMessage(`[]`)
		}, "server.recover operation and loaded protocol version are required"},
		{"expected instance not an object", func(_ *testing.T, f *recoverFixture) {
			f.operation.RequestSnapshot.Parameters = json.RawMessage(`{"expected_instance_ref":"vm-start-test"}`)
		}, "server.recover requires expected_instance_ref naming the current managed instance"},
		{"expected instance missing", func(_ *testing.T, f *recoverFixture) {
			f.operation.RequestSnapshot.Parameters = json.RawMessage(`{"expected_instance_ref":null}`)
		}, "server.recover requires expected_instance_ref naming the current managed instance"},
		{"server already stopped", func(t *testing.T, f *recoverFixture) {
			seedLifecycleTransitions(t, f.store, f.schemas.ProtocolVersion(), "earlier-stop", protocolstate.ServerDraining, protocolstate.ServerStopping, protocolstate.ServerStopped)
		}, "server.recover requires a ready or degraded logical server with a managed instance"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newRecoverFixture(t)
			test.mutate(t, f)
			_, err := f.workflow.BuildPlan(context.Background(), f.operation)
			if err == nil || err.Error() != test.message {
				t.Fatalf("plan error = %v, want %q", err, test.message)
			}
		})
	}
}

// TestServerRecoverPlansFromDegradedServer accepts a degraded server: the
// health gate, not the stored state, decides whether recovery is needed.
func TestServerRecoverPlansFromDegradedServer(t *testing.T) {
	f := newRecoverFixture(t)
	seedLifecycleTransitions(t, f.store, f.schemas.ProtocolVersion(), "earlier-degrade", protocolstate.ServerDegraded)
	if _, err := f.workflow.BuildPlan(context.Background(), f.operation); err != nil {
		t.Fatalf("plan for a degraded server: %v", err)
	}
}

// TestNewServerRecoverWorkflowRequiresDependencies pins the constructor's
// refusals.
func TestNewServerRecoverWorkflowRequiresDependencies(t *testing.T) {
	f := newRecoverFixture(t)
	complete := ServerRecoverConfig{
		Servers: f.store, Adapters: f.registry, Schemas: f.schemas, Profiles: f.profiles, Budget: f.store, AssertionTTL: recoverTestTTL,
	}
	const missing = "lifecycle store, adapter registry, schemas, trusted recovery-profile resolver, and recovery budget store are required"
	const badTTL = "readiness assertion TTL must be in the range 1ns..15m"
	tests := []struct {
		name    string
		mutate  func(*ServerRecoverConfig)
		message string
	}{
		{"no profile resolver", func(c *ServerRecoverConfig) { c.Profiles = nil }, missing},
		{"no budget store", func(c *ServerRecoverConfig) { c.Budget = nil }, missing},
		{"no lifecycle store", func(c *ServerRecoverConfig) { c.Servers = nil }, missing},
		{"zero TTL", func(c *ServerRecoverConfig) { c.AssertionTTL = 0 }, badTTL},
		{"TTL too long", func(c *ServerRecoverConfig) { c.AssertionTTL = 16 * time.Minute }, badTTL},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			config := complete
			test.mutate(&config)
			if _, err := NewServerRecoverWorkflow(config); err == nil || err.Error() != test.message {
				t.Fatalf("constructor error = %v, want %q", err, test.message)
			}
		})
	}
	var nilWorkflow *ServerRecoverWorkflow
	if _, err := nilWorkflow.BuildPlan(context.Background(), f.operation); err == nil {
		t.Fatal("a nil workflow planned server.recover")
	}
}

func TestDecodeRecoverParametersRejectsMalformedJSON(t *testing.T) {
	if _, err := decodeRecoverParameters(json.RawMessage(`{`)); err == nil || err.Error() != "decode server.recover parameters" {
		t.Fatalf("decode error = %v", err)
	}
}
