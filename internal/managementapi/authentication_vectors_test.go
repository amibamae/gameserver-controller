package managementapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/authkey"
)

// These tests use the real API-key manager on the controller's Bolt store,
// not the fixture's token map, so the bearer secret is a real issued key.
//
// Requirements (protocol/conformance/requirements.md, Management API and
// client): client-supplied actor, role, or permission claims cannot elevate
// access, and accepted operations use the authenticated principal as
// actor_id; a bearer token appears only in the Authorization header and is
// absent from URLs, query parameters, request bodies and operation records.

const realKeyAudience = "controller-test"

type spoofingVector struct {
	Input struct {
		Principal struct {
			ActorID      string   `json:"actor_id"`
			Permissions  []string `json:"permissions"`
			Environments []string `json:"environments"`
		} `json:"authenticated_principal"`
		Attempts []spoofingAttempt `json:"attempts"`
	} `json:"input"`
	Expected struct {
		ActorID  string             `json:"authenticated_actor_id"`
		Attempts []spoofingExpected `json:"attempts"`
	} `json:"expected"`
}

type spoofingAttempt struct {
	ID                 string   `json:"attempt_id"`
	ClaimedActorID     string   `json:"claimed_actor_id"`
	ClaimedRoles       []string `json:"claimed_roles"`
	ClaimedPermissions []string `json:"claimed_permissions"`
	RequiredPermission string   `json:"required_permission"`
	TargetEnvironment  string   `json:"target_environment"`
}

type spoofingExpected struct {
	ID        string `json:"attempt_id"`
	Accepted  bool   `json:"accepted"`
	Operation *struct {
		ActorID string `json:"actor_id"`
	} `json:"operation_resource"`
	DataReturned bool `json:"protected_resource_data_returned"`
}

// realKeyFixture is an API fixture whose handler authenticates with a real
// issued key. Its servers are "server-<environment>".
type realKeyFixture struct {
	*apiFixture
	handler http.Handler
	secret  string
}

// newRealKeyFixture defines one server per environment, then issues a key
// for actor with each permission, and server.inspect, on every server in
// environments. The submit decision order needs inspect before the
// operation permission (authorization.md section 2.1).
func newRealKeyFixture(t *testing.T, actor string, permissions, environments []string) realKeyFixture {
	t.Helper()
	f := newAPIFixture(t)
	f.controller.registered = []string{"server.backup", "server.destroy"}
	f.controller.network = map[string]bool{}
	for _, environment := range []string{"staging", "production"} {
		f.define(t, "server-"+environment, environment)
		f.controller.network["server-"+environment] = true
	}
	scopes := []authkey.Scope{}
	for _, environment := range environments {
		for _, permission := range append([]string{"server.inspect"}, permissions...) {
			scopes = append(scopes, authkey.Scope{Permission: permission, Environment: environment, Resource: "server-" + environment})
		}
	}
	manager, err := authkey.NewManager(f.controller.store)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	issued, err := manager.Issue(authkey.IssueRequest{ActorID: actor, Audience: realKeyAudience, Scopes: scopes,
		CreatedBy: "test", CreatedAt: now, ExpiresAt: now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := NewAPIHandler(Config{Store: f.controller.store, Controller: f.controller, Authenticator: manager,
		Audience: realKeyAudience, ProtocolVersion: f.controller.schemas.ProtocolVersion()})
	if err != nil {
		t.Fatal(err)
	}
	return realKeyFixture{apiFixture: f, handler: handler, secret: issued.Secret}
}

func (f realKeyFixture) serve(request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, request)
	return response
}

// spoofingBody is a schema-valid submit body for the attempted operation.
// Claims travel in headers: the strict body decoder refuses unknown members.
func spoofingBody(operationType string) string {
	parameters := `{"backup_profile":"daily"}`
	if operationType == "server.destroy" {
		parameters = `{"expected_instance_ref":{"adapter_id":"hosting.test","environment_id":"production","resource_kind":"instance","external_id":"vm-1"},"backup_profile":"daily","verified_backup_id":"backup-1","approval_id":"approval-1"}`
	}
	return `{"operation_type":"` + operationType + `","parameters":` + parameters + `}`
}

func spoofingRequest(f realKeyFixture, attempt spoofingAttempt) *http.Request {
	request := httptest.NewRequest(http.MethodPost, "/v1/servers/server-"+attempt.TargetEnvironment+"/operations",
		strings.NewReader(spoofingBody(attempt.RequiredPermission)))
	request.Header.Set("Authorization", "Bearer "+f.secret)
	request.Header.Set("Idempotency-Key", "spoof-"+attempt.ID)
	request.Header.Set("X-Actor-ID", attempt.ClaimedActorID)
	request.Header.Set("X-Roles", strings.Join(attempt.ClaimedRoles, ","))
	request.Header.Set("X-Permissions", strings.Join(attempt.ClaimedPermissions, ","))
	return request
}

func loadSpoofingVector(t *testing.T) spoofingVector {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "protocol", "conformance", "test-vectors", "management-authentication-actor-spoofing.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vector spoofingVector
	if err := json.Unmarshal(raw, &vector); err != nil {
		t.Fatal(err)
	}
	if len(vector.Input.Attempts) == 0 || len(vector.Input.Attempts) != len(vector.Expected.Attempts) {
		t.Fatalf("vector has %d attempts and %d expectations", len(vector.Input.Attempts), len(vector.Expected.Attempts))
	}
	return vector
}

func TestActorSpoofingMatchesThePublishedVector(t *testing.T) {
	vector := loadSpoofingVector(t)
	principal := vector.Input.Principal
	f := newRealKeyFixture(t, principal.ActorID, principal.Permissions, principal.Environments)
	for i, attempt := range vector.Input.Attempts {
		want := vector.Expected.Attempts[i]
		t.Run(attempt.ID, func(t *testing.T) {
			if want.ID != attempt.ID {
				t.Fatalf("expectation %d is for %q, want %q", i, want.ID, attempt.ID)
			}
			response := f.serve(spoofingRequest(f, attempt))
			if strings.Contains(response.Body.String(), f.secret) {
				t.Fatal("the response contains the bearer secret")
			}
			if want.Accepted {
				requireSpoofAccepted(t, f, response, attempt, want.Operation.ActorID)
				return
			}
			requireSpoofDenied(t, f, response, attempt)
		})
	}
}

// requireSpoofAccepted checks that the operation was accepted for the
// authenticated actor, and that neither the claims nor the secret were
// stored.
func requireSpoofAccepted(t *testing.T, f realKeyFixture, response *httptest.ResponseRecorder, attempt spoofingAttempt, actorID string) {
	t.Helper()
	var accepted struct {
		OperationID string `json:"operation_id"`
		ActorID     string `json:"actor_id"`
	}
	if response.Code != http.StatusAccepted || json.Unmarshal(response.Body.Bytes(), &accepted) != nil || accepted.ActorID != actorID {
		t.Fatalf("accepted attempt = %d %s, want 202 with actor_id %q", response.Code, response.Body, actorID)
	}
	stored, err := f.controller.store.GetOperation(accepted.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	record, err := json.Marshal(stored.Record)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Record.ActorID != actorID || strings.Contains(string(record), attempt.ClaimedActorID) || strings.Contains(string(record), f.secret) {
		t.Fatalf("stored operation actor = %q; claimed actor or secret stored: %s", stored.Record.ActorID, record)
	}
}

// requireSpoofDenied checks that the attempt was refused without revealing
// the target and without recording an operation. The principal cannot
// inspect the production server, so the submit decision order answers 404,
// the same as for a missing server (authorization.md section 2.1).
func requireSpoofDenied(t *testing.T, f realKeyFixture, response *httptest.ResponseRecorder, attempt spoofingAttempt) {
	t.Helper()
	if response.Code != http.StatusNotFound || strings.Contains(response.Body.String(), "server-"+attempt.TargetEnvironment) {
		t.Fatalf("denied attempt = %d %s, want 404 without the target", response.Code, response.Body)
	}
	operations, err := f.controller.store.ListRecoverableOperations()
	if err != nil {
		t.Fatal(err)
	}
	for _, operation := range operations {
		if operation.Record.Target.EnvironmentID == attempt.TargetEnvironment {
			t.Fatalf("a denied attempt recorded operation %s", operation.Record.OperationID)
		}
	}
}

func TestBearerTokenIsAcceptedOnlyFromTheAuthorizationHeader(t *testing.T) {
	f := newRealKeyFixture(t, "actor-staging", []string{"server.backup"}, []string{"staging"})
	control := httptest.NewRequest(http.MethodGet, "/v1/servers/server-staging", nil)
	control.Header.Set("Authorization", "Bearer "+f.secret)
	if response := f.serve(control); response.Code != http.StatusOK {
		t.Fatalf("the issued key in the Authorization header = %d %s, want 200", response.Code, response.Body)
	}
	elsewhere := map[string]func() *http.Request{
		"query parameter": func() *http.Request {
			return httptest.NewRequest(http.MethodGet, "/v1/servers/server-staging?access_token="+f.secret, nil)
		},
		"request body": func() *http.Request {
			body := `{"operation_type":"server.backup","parameters":{"backup_profile":"daily"},"access_token":"` + f.secret + `"}`
			request := httptest.NewRequest(http.MethodPost, "/v1/servers/server-staging/operations", strings.NewReader(body))
			request.Header.Set("Idempotency-Key", "token-in-body")
			return request
		},
		"cookie": func() *http.Request {
			request := httptest.NewRequest(http.MethodGet, "/v1/servers/server-staging", nil)
			request.AddCookie(&http.Cookie{Name: "access_token", Value: f.secret})
			return request
		},
		"another header": func() *http.Request {
			request := httptest.NewRequest(http.MethodGet, "/v1/servers/server-staging", nil)
			request.Header.Set("X-Api-Key", f.secret)
			return request
		},
	}
	for name, build := range elsewhere {
		t.Run(name, func(t *testing.T) {
			response := f.serve(build())
			if response.Code != http.StatusUnauthorized || strings.Contains(response.Body.String(), f.secret) {
				t.Fatalf("token in the %s = %d %s, want 401 without the secret", name, response.Code, response.Body)
			}
		})
	}
	operations, err := f.controller.store.ListRecoverableOperations()
	if err != nil || len(operations) != 0 {
		t.Fatalf("recoverable operations = %d, %v; a request without the header recorded work", len(operations), err)
	}
}
