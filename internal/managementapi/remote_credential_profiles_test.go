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

const credentialProfileServer = "credential-profile-test"

type remoteCredentialVector struct {
	Input struct {
		Remote struct {
			Audience string                    `json:"expected_audience"`
			Attempts []remoteCredentialAttempt `json:"attempts"`
		} `json:"remote_profile"`
	} `json:"input"`
	Expected struct {
		Attempts []remoteCredentialOutcome `json:"remote_attempts"`
	} `json:"expected"`
}

type remoteCredentialAttempt struct {
	ID             string `json:"case_id"`
	TLS            bool   `json:"tls"`
	SignatureValid bool   `json:"signature_valid"`
	NotExpired     bool   `json:"not_expired"`
	Audience       string `json:"audience"`
	Revoked        bool   `json:"revoked"`
	ActorID        string `json:"authenticated_actor_id"`
}

type remoteCredentialOutcome struct {
	ID            string `json:"case_id"`
	Authenticated bool   `json:"authenticated"`
	HTTPStatus    int    `json:"http_status"`
	ActorID       string `json:"actor_id"`
}

func TestRemoteCredentialProfilesMatchPublishedVector(t *testing.T) {
	vector := loadRemoteCredentialVector(t)
	outcomes := make(map[string]remoteCredentialOutcome, len(vector.Expected.Attempts))
	for _, outcome := range vector.Expected.Attempts {
		outcomes[outcome.ID] = outcome
	}
	for _, attempt := range vector.Input.Remote.Attempts {
		outcome, exists := outcomes[attempt.ID]
		if !exists {
			t.Fatalf("missing expected result for %q", attempt.ID)
		}
		delete(outcomes, attempt.ID)
		t.Run(attempt.ID, func(t *testing.T) {
			checkRemoteCredentialProfile(t, vector.Input.Remote.Audience, attempt, outcome)
		})
	}
	if len(outcomes) != 0 {
		t.Fatalf("%d expected remote results did not match an input case", len(outcomes))
	}
}

func loadRemoteCredentialVector(t *testing.T) remoteCredentialVector {
	t.Helper()
	path := filepath.Join("..", "..", "protocol", "conformance", "test-vectors", "management-authentication-credential-profiles.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var vector remoteCredentialVector
	if err := json.Unmarshal(data, &vector); err != nil {
		t.Fatal(err)
	}
	if len(vector.Input.Remote.Attempts) == 0 || len(vector.Input.Remote.Attempts) != len(vector.Expected.Attempts) {
		t.Fatal("published vector must match every remote attempt to an expected result")
	}
	return vector
}

func checkRemoteCredentialProfile(t *testing.T, audience string, attempt remoteCredentialAttempt, want remoteCredentialOutcome) {
	t.Helper()
	f := newAPIFixture(t)
	manager, err := authkey.NewManager(f.controller.store)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	token := issueRemoteProfileToken(t, manager, now, attempt)
	handler, err := NewAPIHandler(Config{
		Store: f.controller.store, Controller: f.controller, Authenticator: manager,
		Audience: audience, ProtocolVersion: f.controller.schemas.ProtocolVersion(),
		Clock: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}

	base := "https://controller.test"
	if !attempt.TLS {
		base = "http://controller.test"
	}
	request := httptest.NewRequest(http.MethodGet, base+"/v1/capabilities", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != want.HTTPStatus {
		t.Fatalf("capability request returned %d, want %d", response.Code, want.HTTPStatus)
	}
	if want.Authenticated {
		assertRemoteProfileActor(t, f, postRemoteProfileDefinition(handler, base, token), want.ActorID)
		return
	}
	assertRemoteProfileRefused(t, response)
	assertRemoteProfileRefused(t, postRemoteProfileDefinition(handler, base, token))
	pending, err := f.controller.store.ListRecoverableOperations()
	if err != nil || len(pending) != 0 {
		t.Fatalf("denied credential left %d recoverable operations, error %v", len(pending), err)
	}
}

func issueRemoteProfileToken(t *testing.T, manager *authkey.Manager, now time.Time, attempt remoteCredentialAttempt) string {
	t.Helper()
	expires := now.Add(time.Hour)
	if !attempt.NotExpired {
		expires = now
	}
	issued, err := manager.Issue(authkey.IssueRequest{
		ActorID: attempt.ActorID, Audience: attempt.Audience,
		CreatedBy: "test", CreatedAt: now.Add(-time.Hour), ExpiresAt: expires,
		Scopes: []authkey.Scope{{Permission: "server.define", Environment: "staging", Resource: credentialProfileServer}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if attempt.Revoked {
		if err := manager.Revoke(issued.ID, "test", now.Add(-time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if attempt.SignatureValid {
		return issued.Secret
	}
	// Keep the issued key ID and valid encoding while changing the test secret.
	prefix, secret, found := strings.Cut(issued.Secret, issued.ID+"_")
	if !found || secret == "" {
		t.Fatal("issued test credential did not contain its key ID and secret")
	}
	replacement := "A"
	if secret[0] == 'A' {
		replacement = "B"
	}
	return prefix + issued.ID + "_" + replacement + secret[1:]
}

func postRemoteProfileDefinition(handler http.Handler, base, token string) *httptest.ResponseRecorder {
	body := `{"operation_type":"server.define","parameters":` + definitionFor(credentialProfileServer, "staging", "Credential Profile Test") + "}"
	request := httptest.NewRequest(http.MethodPost, base+"/v1/servers", strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Idempotency-Key", "credential-profile-define")
	request.Header.Set("X-Actor-ID", "client-claimed-actor")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func assertRemoteProfileRefused(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	const problem = "{\"type\":\"about:blank\",\"title\":\"Unauthorized\",\"status\":401}\n"
	if response.Code != http.StatusUnauthorized || response.Body.String() != problem ||
		response.Header().Get("Location") != "" || response.Header().Get("WWW-Authenticate") != "Bearer" {
		t.Fatalf("rejected credential returned status %d, want only the generic 401 challenge", response.Code)
	}
}

func assertRemoteProfileActor(t *testing.T, f *apiFixture, response *httptest.ResponseRecorder, wantActor string) {
	t.Helper()
	operationID, hasLocation := strings.CutPrefix(response.Header().Get("Location"), "/v1/operations/")
	if response.Code != http.StatusAccepted || !hasLocation || operationID == "" {
		t.Fatalf("valid credential submit returned %d without an accepted operation", response.Code)
	}
	stored, err := f.controller.store.GetOperation(operationID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Record.ActorID != wantActor {
		t.Fatalf("stored actor = %q, want authenticated actor %q", stored.Record.ActorID, wantActor)
	}
}
