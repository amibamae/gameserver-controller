package vultrhosting

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
	"github.com/amibamae/gameserver-controller/internal/vultrapi"
)

// Requirement L84: adapter logs and errors redact secrets. The canary stands
// in for the Vultr API token; every scripted provider reply below echoes it.
const tokenCanary = "VULTR-TOKEN-CANARY-7f3a9c2e51d84b06"

type canaryCredentials struct{}

func (canaryCredentials) WithCredential(reference string, use func([]byte) error) error {
	if reference != testTokenRef {
		return errors.New("unexpected credential reference")
	}
	return use([]byte(tokenCanary))
}

// echoTransport answers every request with one scripted reply and records
// the Authorization header, so a test can show the canary was really sent.
type echoTransport struct {
	status        int
	body          string
	transportErr  error
	authorization []string
}

func (e *echoTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	e.authorization = append(e.authorization, request.Header.Get("Authorization"))
	if e.transportErr != nil {
		return nil, e.transportErr
	}
	return &http.Response{StatusCode: e.status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(e.body)), Request: request}, nil
}

// realClientRegistry registers the adapter with the production Vultr client,
// pointed at the scripted transport.
func realClientRegistry(t *testing.T, transport *echoTransport) *adapter.Registry {
	t.Helper()
	schemas, err := schemaregistry.Load()
	if err != nil {
		t.Fatal(err)
	}
	registry, err := adapter.NewRegistry(schemas)
	if err != nil {
		t.Fatal(err)
	}
	client, err := vultrapi.NewClientAt("https://api.example.invalid/v2", &http.Client{Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	vultr, err := newAdapter(Config{AdapterID: testAdapterID, EnvironmentID: testEnv, APITokenRef: testTokenRef},
		schemas.ProtocolVersion(), canaryCredentials{}, client)
	if err != nil {
		t.Fatal(err)
	}
	vultr.now = func() time.Time { return testClock }
	if err := registry.Register(vultr); err != nil {
		t.Fatal(err)
	}
	return registry
}

var echoedBody = `{"error":"invalid API key ` + tokenCanary + `","status":401,"authorization":"Bearer ` + tokenCanary + `"}`

func TestVultrFailuresNeverRevealTheAPIToken(t *testing.T) {
	inspect := inspectInputJSON("inst-1")
	find := findInputJSON(testKey)
	tests := []struct {
		name       string
		capability string
		input      string
		transport  echoTransport
		wantErr    string
	}{
		{"inspect 401", capabilityInspect, inspect, echoTransport{status: 401, body: echoedBody},
			"Vultr instance inspection failed; the instance state is unknown"},
		{"inspect 403", capabilityInspect, inspect, echoTransport{status: 403, body: echoedBody},
			"Vultr instance inspection failed; the instance state is unknown"},
		{"inspect 429", capabilityInspect, inspect, echoTransport{status: 429, body: echoedBody},
			"Vultr instance inspection failed; the instance state is unknown"},
		{"inspect 500", capabilityInspect, inspect, echoTransport{status: 500, body: echoedBody},
			"Vultr instance inspection failed; the instance state is unknown"},
		{"inspect malformed 200", capabilityInspect, inspect, echoTransport{status: 200, body: echoedBody},
			"Vultr instance inspection failed; the instance state is unknown"},
		{"inspect transport failure", capabilityInspect, inspect, echoTransport{transportErr: errors.New("proxy refused Bearer " + tokenCanary)},
			"Vultr instance inspection failed; the instance state is unknown"},
		{"find 401", capabilityFind, find, echoTransport{status: 401, body: echoedBody},
			"Vultr inventory lookup failed; matches are unknown"},
		{"find 500", capabilityFind, find, echoTransport{status: 500, body: echoedBody},
			"Vultr inventory lookup failed; matches are unknown"},
		{"find malformed 200", capabilityFind, find, echoTransport{status: 200, body: echoedBody},
			"Vultr inventory lookup failed; matches are unknown"},
		{"find transport failure", capabilityFind, find, echoTransport{transportErr: errors.New("proxy refused Bearer " + tokenCanary)},
			"Vultr inventory lookup failed; matches are unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			transport := tt.transport
			response, err := realClientRegistry(t, &transport).Invoke(context.Background(), testAdapterID, testRequest(tt.capability, tt.input))
			requireCanarySent(t, transport.authorization)
			if strings.Contains(errorText(err), tokenCanary) {
				t.Fatalf("error contains the API token: %q", errorText(err))
			}
			if errorText(err) != tt.wantErr {
				t.Fatalf("error = %q, want %q", errorText(err), tt.wantErr)
			}
			requireNoCanary(t, response)
		})
	}
}

// A 404 yields an unknown-state observation, not an error. Its output and
// diagnostics must not carry the echoed body either.
func TestVultrNotFoundObservationNeverRevealsTheAPIToken(t *testing.T) {
	transport := echoTransport{status: 404, body: echoedBody}
	response, err := realClientRegistry(t, &transport).Invoke(context.Background(), testAdapterID, testRequest(capabilityInspect, inspectInputJSON("inst-1")))
	if err != nil {
		t.Fatalf("404 inspect error = %v, want an unknown-state observation", err)
	}
	requireCanarySent(t, transport.authorization)
	var output inspectOutput
	if err := json.Unmarshal(response.Result.Output, &output); err != nil || output.State != "unknown" {
		t.Fatalf("404 inspect output = %s, want state unknown", response.Result.Output)
	}
	requireNoCanary(t, response)
}

func requireCanarySent(t *testing.T, authorization []string) {
	t.Helper()
	if len(authorization) == 0 || authorization[0] != "Bearer "+tokenCanary {
		t.Fatalf("Authorization headers = %q, want the canary token sent", authorization)
	}
}

func requireNoCanary(t *testing.T, response adapter.InvokeResponse) {
	t.Helper()
	encoded, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), tokenCanary) {
		t.Fatalf("invocation response contains the API token: %s", encoded)
	}
}
