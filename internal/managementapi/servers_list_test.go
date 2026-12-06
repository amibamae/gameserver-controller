package managementapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/authkey"
)

// TestServerListLimitsAndFilters pins list paging rules that the other
// server read tests leave open: the accepted limit range, and listing across
// environments when no environment filter is given.
func TestServerListLimitsAndFilters(t *testing.T) {
	f := newAPIFixture(t)
	f.define(t, "a-1", "staging")
	f.define(t, "a-2", "staging")
	f.define(t, "p-1", "production")
	f.define(t, "p-2", "production")
	reader := f.as("reader",
		authkey.Scope{Permission: "server.inspect", Environment: "staging", Resource: "a-1"},
		authkey.Scope{Permission: "server.inspect", Environment: "staging", Resource: "a-2"},
		authkey.Scope{Permission: "server.inspect", Environment: "production", Resource: "p-1"})
	for _, tc := range []struct {
		query string
		code  int
		ids   string
		more  bool
	}{
		{query: "?limit=abc", code: http.StatusBadRequest},
		{query: "?limit=-1", code: http.StatusBadRequest},
		{query: "?limit=200", code: http.StatusOK, ids: "a-1,a-2,p-1"},
		{query: "?limit=1", code: http.StatusOK, ids: "a-1", more: true},
		{query: "", code: http.StatusOK, ids: "a-1,a-2,p-1"},
		{query: "?environment_id=production", code: http.StatusOK, ids: "p-1"},
		{query: "?environment_id=unknown", code: http.StatusOK, ids: ""},
	} {
		t.Run("query "+tc.query, func(t *testing.T) {
			response := f.do(http.MethodGet, "/v1/servers"+tc.query, reader, "", "")
			if response.Code != tc.code {
				t.Fatalf("status = %d, want %d: %s", response.Code, tc.code, response.Body.String())
			}
			if tc.code != http.StatusOK {
				if got := protocolCode(t, response); got != "core.validation.invalid_request" {
					t.Fatalf("error code = %v", got)
				}
				return
			}
			var page struct {
				Items []struct {
					ServerID string `json:"server_id"`
				} `json:"items"`
				NextCursor string `json:"next_cursor"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
				t.Fatal(err)
			}
			ids := []string{}
			for _, item := range page.Items {
				ids = append(ids, item.ServerID)
			}
			if strings.Join(ids, ",") != tc.ids || (page.NextCursor != "") != tc.more {
				t.Fatalf("page = %v next=%q, want %s more=%v", ids, page.NextCursor, tc.ids, tc.more)
			}
		})
	}
}
