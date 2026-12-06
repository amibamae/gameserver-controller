package managementapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/authkey"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// Requirement (protocol/conformance/requirements.md, Schema and message
// validation): identifiers remain opaque. common-types.md section 2: an
// implementation MUST NOT parse, normalize, case-fold, or derive meaning from
// an identifier. The identifier schema allows any non-control characters.

// opaqueServerIDs differ only in ways a normalizing implementation would
// erase: case, leading zeros, and characters with meaning in paths and URLs.
var opaqueServerIDs = []string{"Server-1", "server-1", "007", "7", "a/b c%2F", "Ünïcode-サーバー"}

// defineOpaque defines one server through the API and runs the definition.
// The display name records the definition's position, so a lookup that
// returns another server is detected.
func defineOpaque(t *testing.T, f *apiFixture, index int, serverID string) {
	t.Helper()
	parameters := map[string]any{"server_id": serverID, "environment_id": "staging", "display_name": fmt.Sprintf("opaque %d", index),
		"hosting_profile": "vultr-small", "storage_profile": "wasabi-worlds",
		"game":      map[string]any{"adapter_id": "game.paper", "release_channel": "stable"},
		"execution": map[string]any{"adapter_id": "execution.systemd", "profile": "paper-default"}}
	body, err := json.Marshal(map[string]any{"operation_type": "server.define", "parameters": parameters})
	if err != nil {
		t.Fatal(err)
	}
	token := f.as(fmt.Sprintf("definer%d", index), authkey.Scope{Permission: "server.define", Environment: "staging", Resource: serverID})
	response := f.do(http.MethodPost, "/v1/servers", token, fmt.Sprintf("opaque-define-%d", index), string(body))
	var operation store.OperationRecord
	if response.Code != http.StatusAccepted || json.Unmarshal(response.Body.Bytes(), &operation) != nil {
		t.Fatalf("define %q = %d %s", serverID, response.Code, response.Body)
	}
	if operation.Target.ServerID != serverID {
		t.Fatalf("accepted target server_id = %q, want %q unchanged", operation.Target.ServerID, serverID)
	}
	finished, err := f.engine.Run(context.Background(), operation.OperationID)
	if err != nil || finished.Record.Status != protocolstate.OperationSucceeded {
		t.Fatalf("define %q ran to %q, %v", serverID, finished.Record.Status, err)
	}
}

// getOpaque reads one server with a token scoped to exactly scopedID.
func getOpaque(f *apiFixture, index int, scopedID, pathID string) (int, map[string]any) {
	token := f.as(fmt.Sprintf("reader%d", index), authkey.Scope{Permission: "server.inspect", Environment: "staging", Resource: scopedID})
	response := f.do(http.MethodGet, "/v1/servers/"+url.PathEscape(pathID), token, "", "")
	var view map[string]any
	if response.Code == http.StatusOK && json.Unmarshal(response.Body.Bytes(), &view) != nil {
		return 0, nil
	}
	return response.Code, view
}

func TestServerIdentifiersStayOpaque(t *testing.T) {
	f := newAPIFixture(t)
	for i, id := range opaqueServerIDs {
		defineOpaque(t, f, i, id)
	}
	servers, err := f.controller.store.ListLogicalServers()
	if err != nil || len(servers) != len(opaqueServerIDs) {
		t.Fatalf("stored servers = %d, %v; want %d distinct servers", len(servers), err, len(opaqueServerIDs))
	}
	for i, id := range opaqueServerIDs {
		t.Run(fmt.Sprintf("read %q", id), func(t *testing.T) {
			code, view := getOpaque(f, i, id, id)
			if code != http.StatusOK || view["server_id"] != id || view["display_name"] != fmt.Sprintf("opaque %d", i) {
				t.Fatalf("GET %q = %d server_id=%v display_name=%v; want 200, the same ID and definition %d", id, code, view["server_id"], view["display_name"], i)
			}
		})
	}
}

func TestServerScopesNeverMatchANormalizedIdentifier(t *testing.T) {
	f := newAPIFixture(t)
	for i, id := range opaqueServerIDs {
		defineOpaque(t, f, i, id)
	}
	// Each pair names two different servers. A scope for one must not
	// reveal the other.
	pairs := [][2]string{{"server-1", "Server-1"}, {"Server-1", "server-1"}, {"7", "007"}, {"007", "7"}}
	for i, pair := range pairs {
		t.Run(fmt.Sprintf("scope %q reads %q", pair[0], pair[1]), func(t *testing.T) {
			if code, _ := getOpaque(f, 100+i, pair[0], pair[1]); code != http.StatusNotFound {
				t.Fatalf("GET %q with a scope for %q = %d, want 404", pair[1], pair[0], code)
			}
		})
	}
}
