package adapterprocess

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
)

func TestServeClassifiesInvocationErrorsWithoutExposingDetails(t *testing.T) {
	version := loadSchemas(t).ProtocolVersion()
	request, err := json.Marshal(invokeRequest(version, time.Now().Add(time.Minute)))
	if err != nil {
		t.Fatal(err)
	}
	privateDetail := errors.New("fixture-only provider detail")
	tests := []struct {
		name     string
		err      error
		category string
	}{
		{name: "internal error", err: privateDetail, category: "internal"},
		{name: "possible effects", err: &adapter.InvocationError{MayHaveSideEffects: true, Cause: privateDetail}, category: "provider_failure"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			impl := fakeadapter.New(fakeDescriptor(version, capabilityRef))
			if err := impl.SetScript(capabilityRef, fakeadapter.Reply{Err: test.err}); err != nil {
				t.Fatal(err)
			}
			replies := serveLines(t, impl, initializeLine(version), string(request))
			if len(replies) != 2 || replies[0].Error != nil {
				t.Fatalf("expected successful initialization and one invoke reply, got %+v", replies)
			}
			result := replies[1]
			if result.Error == nil || string(result.ID) != `"request-1"` || len(result.Result) != 0 {
				t.Fatalf("expected a JSON-RPC error for request-1, got %+v", result)
			}
			assertSafeInvocationError(t, result.Error, test.category)
		})
	}
}

func assertSafeInvocationError(t *testing.T, response *rpcError, category string) {
	t.Helper()
	const message = "capability invocation failed"
	if response.Code != codeServerError || response.Message != message {
		t.Fatalf("unexpected JSON-RPC error %d %q", response.Code, response.Message)
	}
	var data map[string]any
	if err := json.Unmarshal(response.Data, &data); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"code": "adapterprocess.invocation_failed", "category": category,
		"message": message, "retryable": false,
	}
	if !reflect.DeepEqual(data, want) {
		t.Fatalf("invocation error data = %v, want %v", data, want)
	}
}
