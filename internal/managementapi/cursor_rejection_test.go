package managementapi

import (
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/authkey"
)

// management.pagination.cursor-scope requires a generic error with no
// resource items, metadata, or indication of which scope check failed.
func TestCursorScopeMismatchReturnsOnlyGenericProblem(t *testing.T) {
	f := newAPIFixture(t)
	var scopes []authkey.Scope
	for _, s := range []struct{ id, env string }{{"stage-a", "staging"}, {"stage-b", "staging"}, {"prod-c", "production"}} {
		f.define(t, s.id, s.env)
		scopes = append(scopes, authkey.Scope{Permission: "server.inspect", Environment: s.env, Resource: s.id})
	}
	owner := f.as("first", scopes...)
	other := f.as("second", scopes...)
	const list = "/v1/servers?limit=1&environment_id="
	page := f.do(http.MethodGet, list+"staging", owner, "", "")
	var first struct {
		Next string `json:"next_cursor"`
	}
	if page.Code != http.StatusOK {
		t.Fatalf("list = %d %s", page.Code, page.Body)
	}
	if err := json.Unmarshal(page.Body.Bytes(), &first); err != nil || first.Next == "" {
		t.Fatalf("missing first page cursor: %s, %v", page.Body, err)
	}
	cursor := "&cursor=" + url.QueryEscape(first.Next)
	for _, tc := range []struct{ name, token, env string }{{"different actor", other, "staging"}, {"different filter", owner, "production"}} {
		t.Run(tc.name, func(t *testing.T) {
			response := f.do(http.MethodGet, list+tc.env+cursor, tc.token, "", "")
			if response.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", response.Code)
			}
			var got map[string]any
			if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			want := map[string]any{"type": "about:blank", "title": "Bad Request", "status": float64(400),
				"protocol_error": map[string]any{"code": "core.validation.invalid_request", "category": "validation", "message": "The request is invalid.", "retryable": false}}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("cursor rejection = %s, want only the generic invalid-request problem", response.Body)
			}
		})
	}
	// Neither rejected use consumes or advances the original actor's cursor.
	next := f.do(http.MethodGet, list+"staging"+cursor, owner, "", "")
	var pageTwo struct {
		Items []struct {
			ID string `json:"server_id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(next.Body.Bytes(), &pageTwo); err != nil {
		t.Fatal(err)
	}
	if next.Code != http.StatusOK || len(pageTwo.Items) != 1 || pageTwo.Items[0].ID != "stage-b" {
		t.Fatalf("same-scope continuation = %d %s", next.Code, next.Body)
	}
}
