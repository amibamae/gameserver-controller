package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/authkey"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

// Requirement (protocol/conformance/requirements.md): client session expiry
// alone does not cancel or pause an already accepted durable operation or
// require a client token refresh. Vector:
// operation-survives-client-session-expiry.json. These tests take an
// operation that is in flight (its adapter accepted the work and the step is
// waiting), end the submitting actor's API key, and then let the engine
// finish the operation.

const sessionExpiryAudience = "controller-session-test"

// sessionEnd makes an issued key stop authenticating and returns the time at
// which the controller would next check it.
type sessionEnd func(t *testing.T, manager *authkey.Manager, issued authkey.IssuedKey) time.Time

func expireKey(t *testing.T, _ *authkey.Manager, issued authkey.IssuedKey) time.Time {
	t.Helper()
	time.Sleep(time.Until(issued.ExpiresAt) + 10*time.Millisecond)
	return time.Now().UTC()
}

func revokeKey(t *testing.T, manager *authkey.Manager, issued authkey.IssuedKey) time.Time {
	t.Helper()
	now := time.Now().UTC()
	if err := manager.Revoke(issued.ID, "operator-security", now); err != nil {
		t.Fatalf("revoke the submitting key: %v", err)
	}
	return now
}

func TestAcceptedOperationContinuesAfterClientSessionEnds(t *testing.T) {
	for name, end := range map[string]sessionEnd{"key expired": expireKey, "key revoked": revokeKey} {
		t.Run(name, func(t *testing.T) {
			fixture := newEngineFixture(t, "session-expiry", "1", []fakeadapter.Reply{{
				Outcome: adapter.OutcomeAccepted, Output: json.RawMessage(testExternalRef),
				ExternalOperationRef: json.RawMessage(testExternalRef), ObservedAt: time.Now().UTC(),
			}})
			manager, issued := issueSubmittingKey(t, fixture)

			inFlight, err := fixture.engine.Run(context.Background(), fixture.operation.Record.OperationID)
			if err != nil {
				t.Fatal(err)
			}
			if inFlight.Record.Status != protocolstate.OperationWaiting || inFlight.Record.Steps[0].Status != protocolstate.StepWaiting {
				t.Fatalf("operation before the session ends = %s/%s, want waiting/waiting", inFlight.Record.Status, inFlight.Record.Steps[0].Status)
			}

			after := end(t, manager, issued)
			if _, err := manager.Authenticate(issued.Secret, sessionExpiryAudience, after); !errors.Is(err, authkey.ErrUnauthenticated) || err.Error() != "unauthenticated" {
				t.Fatalf("submitting key after the session ended: err = %v, want unauthenticated", err)
			}

			fixture.definition.resolution = Resolution{
				State: ResolutionCompleted, Output: json.RawMessage(testExternalRef),
				ExternalOperationRef: json.RawMessage(testExternalRef),
			}
			finished, err := fixture.engine.Run(context.Background(), fixture.operation.Record.OperationID)
			if err != nil {
				t.Fatalf("continue after the session ended: %v", err)
			}
			requireContinuedWithoutSession(t, fixture, finished.Record.Status, issued)
		})
	}
}

// issueSubmittingKey issues the API key of the actor that submitted the
// fixture operation and proves it authenticates before the session ends.
func issueSubmittingKey(t *testing.T, fixture engineFixture) (*authkey.Manager, authkey.IssuedKey) {
	t.Helper()
	manager, err := authkey.NewManager(fixture.store)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	issued, err := manager.Issue(authkey.IssueRequest{
		ActorID: fixture.operation.Record.ActorID, Audience: sessionExpiryAudience,
		Scopes:    []authkey.Scope{{Permission: testOperationType, Environment: "staging", Resource: "server-1"}},
		CreatedBy: "test", CreatedAt: now.Add(-time.Hour), ExpiresAt: now.Add(150 * time.Millisecond),
	})
	if err != nil {
		t.Fatal(err)
	}
	principal, err := manager.Authenticate(issued.Secret, sessionExpiryAudience, now)
	if err != nil {
		t.Fatalf("submitting key before the session ends: %v", err)
	}
	if principal.ActorID != fixture.operation.Record.ActorID {
		t.Fatalf("submitting key actor = %q, want the operation actor %q", principal.ActorID, fixture.operation.Record.ActorID)
	}
	return manager, issued
}

// requireContinuedWithoutSession checks that the operation finished on its
// own: no second adapter call, no resume authorization, the original actor
// kept, and no token material in the durable record.
func requireContinuedWithoutSession(t *testing.T, fixture engineFixture, status protocolstate.OperationStatus, issued authkey.IssuedKey) {
	t.Helper()
	if status != protocolstate.OperationSucceeded {
		t.Fatalf("operation after the session ended = %s, want succeeded", status)
	}
	if calls := len(fixture.adapter.Calls()); calls != 1 {
		t.Fatalf("adapter calls = %d, want 1 (continuation must not redispatch)", calls)
	}
	if fixture.authorizer.operatorID != "" {
		t.Fatalf("continuation asked for resume authorization by %q; unchanged authorization needs none", fixture.authorizer.operatorID)
	}
	stored, err := fixture.store.GetOperation(fixture.operation.Record.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Record.ActorID != fixture.operation.Record.ActorID {
		t.Fatalf("stored actor = %q, want %q", stored.Record.ActorID, fixture.operation.Record.ActorID)
	}
	encoded, err := json.Marshal(stored.Record)
	if err != nil {
		t.Fatal(err)
	}
	// The token is "<prefix><hex id>_<base64url secret>". The secret itself
	// can contain "_", so split after the ID, not at the last underscore: a
	// short tail can occur in the record by chance.
	_, secret, found := strings.Cut(issued.Secret, issued.ID+"_")
	if !found || len(secret) < 40 {
		t.Fatalf("issued token does not end in a full secret after key ID %q", issued.ID)
	}
	if strings.Contains(string(encoded), secret) || strings.Contains(string(encoded), issued.Secret) {
		t.Fatal("the durable operation record contains the bearer token secret")
	}
}
