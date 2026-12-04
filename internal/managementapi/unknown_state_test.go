package managementapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/authkey"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// unknownStateErr is how the store reports a stored record whose state is
// outside the protocol's closed set.
var unknownStateErr = fmt.Errorf("%w: %w: operation or step status", store.ErrCorruptStore, store.ErrUnknownState)

type problemBody struct {
	Title         string         `json:"title"`
	Status        int            `json:"status"`
	ProtocolError *protocolError `json:"protocol_error"`
}

func decodeProblem(t *testing.T, response *httptest.ResponseRecorder) problemBody {
	t.Helper()
	var body problemBody
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("problem body %q: %v", response.Body.String(), err)
	}
	return body
}

func TestWriteStoreProblem(t *testing.T) {
	want := protocolError{Code: "core.compatibility.unknown_state", Category: "compatibility_failure",
		Message: "A stored server or operation has a state this controller does not recognize."}
	for _, tc := range []struct {
		name string
		err  error
		want *protocolError
	}{
		{name: "unknown stored state", err: unknownStateErr, want: &want},
		{name: "other corruption", err: fmt.Errorf("%w: invalid stored operation", store.ErrCorruptStore)},
		{name: "other failure", err: errors.New("disk full")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			writeStoreProblem(response, tc.err)
			body := decodeProblem(t, response)
			if response.Code != http.StatusInternalServerError || body.Status != http.StatusInternalServerError || body.Title != "Internal Server Error" {
				t.Fatalf("status %d, body %+v", response.Code, body)
			}
			if response.Header().Get("Content-Type") != "application/problem+json" {
				t.Fatalf("content type %q", response.Header().Get("Content-Type"))
			}
			if (body.ProtocolError == nil) != (tc.want == nil) || (tc.want != nil && *body.ProtocolError != *tc.want) {
				t.Fatalf("protocol_error = %+v, want %+v", body.ProtocolError, tc.want)
			}
		})
	}
}

func TestGetOperationReportsAnUnknownStoredState(t *testing.T) {
	repository := testOperationRepositoryWithRecord()
	repository.err = unknownStateErr
	handler := handlerFor(t, repository, authkey.Principal{KeyID: "key-1", ActorID: "automation", Scopes: []authkey.Scope{{Permission: "server.inspect", Environment: "staging", Resource: "server-1"}}})
	response := authenticatedGet(handler, "/v1/operations/op-1")
	body := decodeProblem(t, response)
	if response.Code != http.StatusInternalServerError || body.ProtocolError == nil || body.ProtocolError.Code != "core.compatibility.unknown_state" {
		t.Fatalf("status %d, body %s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), "step status") || strings.Contains(response.Body.String(), "op-1") {
		t.Fatalf("problem disclosed store detail: %s", response.Body.String())
	}
}
