package adapterprocess

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
)

// An adapter must explicitly reject a capability it does not advertise
// (protocol/adapters/README.md, step 4; requirements L80). The process
// server answers before it attaches streams or calls the adapter, with the
// unsupported_capability error category. A stream capability counts as
// advertised only when the session negotiated local streams, matching what
// adapter.describe returns.
func TestServeRejectsUnadvertisedCapabilityBeforeInvoking(t *testing.T) {
	version := loadSchemas(t).ProtocolVersion()
	tests := []struct {
		name       string
		advertised string
		requested  string
	}{
		{name: "capability not in descriptor", advertised: "hosting.fake.other", requested: capabilityRef},
		{name: "stream capability without negotiated streams", advertised: "storage.object.put", requested: "storage.object.put"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			call := invokeRequest(version, time.Now().Add(time.Minute))
			call.Params.Capability = test.requested
			request, err := json.Marshal(call)
			if err != nil {
				t.Fatal(err)
			}
			impl := fakeadapter.New(fakeDescriptor(version, test.advertised))
			replies := serveLines(t, impl, initializeLine(version), string(request))
			if len(replies) != 2 || replies[0].Error != nil {
				t.Fatalf("expected successful initialization and one invoke reply, got %+v", replies)
			}
			assertUnsupportedCapability(t, replies[1])
			if calls := impl.Calls(); len(calls) != 0 {
				t.Fatalf("adapter was invoked %d times for an unadvertised capability", len(calls))
			}
		})
	}
}

func assertUnsupportedCapability(t *testing.T, reply envelope) {
	t.Helper()
	if reply.Error == nil || string(reply.ID) != `"request-1"` || len(reply.Result) != 0 {
		t.Fatalf("expected a JSON-RPC error for request-1, got %+v", reply)
	}
	const message = "capability is not advertised by this adapter"
	if reply.Error.Code != codeServerError || reply.Error.Message != message {
		t.Fatalf("JSON-RPC error = %d %q, want %d %q", reply.Error.Code, reply.Error.Message, codeServerError, message)
	}
	var data map[string]any
	if err := json.Unmarshal(reply.Error.Data, &data); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"code": "adapterprocess.unsupported_capability", "category": "unsupported_capability",
		"message": message, "retryable": false,
	}
	if !reflect.DeepEqual(data, want) {
		t.Fatalf("error data = %v, want %v", data, want)
	}
}
