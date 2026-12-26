package cloudflaredns

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

const (
	upsertCapability = "integration.dns.record.upsert"
	deleteCapability = "integration.dns.record.delete"
	backendName      = "paper-main.backends.example.com"
	// bodyCanary is in every injected reply and transport error. It must
	// never reach an adapter result.
	bodyCanary = "provider-body-canary"
)

// fault replaces the reply to one Cloudflare call.
type fault struct {
	// method and call select the Nth request (1-based) with this method.
	method string
	call   int
	// applied lets Cloudflare process the request before its reply is lost.
	applied bool
	reply   func(*http.Request) (*http.Response, error)
}

// faultTransport passes requests to the fake Cloudflare server and injects at
// most one fault.
type faultTransport struct {
	fault fault
	// before runs ahead of every request with its method and per-method count.
	before func(method string, call int)
	// after runs once the reply to a request is ready.
	after func(method string, call int)
	calls map[string]int
}

func (f *faultTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	f.calls[request.Method]++
	call := f.calls[request.Method]
	if f.before != nil {
		f.before(request.Method, call)
	}
	if f.after != nil {
		defer f.after(request.Method, call)
	}
	if request.Method != f.fault.method || call != f.fault.call {
		return http.DefaultTransport.RoundTrip(request)
	}
	if f.fault.applied {
		response, err := http.DefaultTransport.RoundTrip(request)
		if err != nil {
			return nil, err
		}
		if err := response.Body.Close(); err != nil {
			return nil, err
		}
	}
	return f.fault.reply(request)
}

func (f *faultTransport) mutations() int {
	return f.calls[http.MethodPost] + f.calls[http.MethodPatch] + f.calls[http.MethodDelete]
}

// expireCall gives the Nth Cloudflare call a short client timeout. Earlier
// calls keep the normal one, so a slow machine cannot fail them.
func (h *harness) expireCall(transport *faultTransport, n int) {
	expire := func() { h.impl.client.http.Timeout = 50 * time.Millisecond }
	if n == 1 {
		expire()
		return
	}
	transport.after = func(string, int) {
		if transport.mutations()+transport.calls[http.MethodGet] == n-1 {
			expire()
		}
	}
}

func (h *harness) inject(f fault) *faultTransport {
	transport := &faultTransport{fault: f, calls: map[string]int{}}
	h.impl.client.http.Transport = transport
	return transport
}

func replyWith(status int, body string) func(*http.Request) (*http.Response, error) {
	return func(request *http.Request) (*http.Response, error) {
		header := http.Header{"Location": {"https://redirect.invalid/"}, "Retry-After": {"1"}}
		return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
	}
}

func replyStatus(status int) func(*http.Request) (*http.Response, error) {
	return replyWith(status, `{"success":false,"errors":[{"code":1,"message":"`+bodyCanary+`"}],"result":null}`)
}

func transportFailure(*http.Request) (*http.Response, error) {
	return nil, errors.New("connection reset " + bodyCanary + " " + testToken)
}

// interruptedBody is a 200 whose body ends before its declared length.
func interruptedBody(request *http.Request) (*http.Response, error) {
	body := io.MultiReader(strings.NewReader(`{"success":true,"result":[`), brokenReader{})
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(body), Request: request}, nil
}

type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

// untilTimeout never answers; it ends when the request's context does.
func untilTimeout(request *http.Request) (*http.Response, error) {
	<-request.Context().Done()
	return nil, request.Context().Err()
}

// change is one capability call whose Cloudflare calls the tests fail.
type change struct {
	name       string
	capability string
	// existing lists the record's values and TTL before the change.
	existing    []string
	existingTTL int
	// values is the requested set for an upsert.
	values []string
	// method and call name the Cloudflare call that fails.
	method string
	call   int
}

func (c change) start(t *testing.T) (*harness, any) {
	t.Helper()
	h := newHarness(t)
	for _, value := range c.existing {
		h.fake.add(backendName, "A", value, c.existingTTL, false)
	}
	if c.capability == deleteCapability {
		return h, deleteInput{Record: h.target(backendName), EnvironmentID: "test"}
	}
	return h, h.backendUpsert(c.values...)
}

// firstCalls fail on the first Cloudflare change; laterCalls fail on the
// second, after the first one succeeded.
var (
	firstCalls = []change{
		{name: "create", capability: upsertCapability, values: []string{"203.0.113.20"}, method: http.MethodPost, call: 1},
		{name: "change TTL", capability: upsertCapability, existing: []string{"203.0.113.20"}, existingTTL: 300, values: []string{"203.0.113.20"}, method: http.MethodPatch, call: 1},
		{name: "delete", capability: deleteCapability, existing: []string{"203.0.113.20"}, existingTTL: 60, method: http.MethodDelete, call: 1},
	}
	laterCalls = []change{
		{name: "create then create", capability: upsertCapability, values: []string{"203.0.113.20", "203.0.113.21"}, method: http.MethodPost, call: 2},
		{name: "create then delete", capability: upsertCapability, existing: []string{"203.0.113.20"}, existingTTL: 60, values: []string{"203.0.113.99"}, method: http.MethodDelete, call: 1},
		{name: "change TTL twice", capability: upsertCapability, existing: []string{"203.0.113.20", "203.0.113.21"}, existingTTL: 300, values: []string{"203.0.113.20", "203.0.113.21"}, method: http.MethodPatch, call: 2},
		{name: "delete twice", capability: deleteCapability, existing: []string{"203.0.113.20", "203.0.113.21"}, existingTTL: 60, method: http.MethodDelete, call: 2},
	}
)

// expectReason checks the outcome, state and reason, and that no token or
// provider text reached the result.
func expectReason(t *testing.T, response adapter.InvokeResponse, output map[string]any, outcome, state, reason string) {
	t.Helper()
	envelope := map[string]adapter.Outcome{"accepted": adapter.OutcomeAccepted, "outcome_unknown": adapter.OutcomeUnknown}[outcome]
	if envelope == "" {
		envelope = adapter.OutcomeCompleted
	}
	expect(t, response, output, outcome, state, envelope)
	if got, _ := output["reason_code"].(string); got != reason {
		t.Fatalf("reason = %q, want %q", got, reason)
	}
	text := string(response.Result.Output)
	if strings.Contains(text, testToken) || strings.Contains(text, bodyCanary) {
		t.Fatalf("result leaks the token or a provider reply: %s", text)
	}
}
