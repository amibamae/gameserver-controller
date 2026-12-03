package proxmoxapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const testToken = "gsc@pve!controller=0b9a2f1e-3c4d-4e5f-8a9b-1c2d3e4f5a6b"

var testTokenBytes = []byte(testToken)

// newTestClient serves handler over TLS and returns a client trusting it.
func newTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	client, err := NewClient(server.URL, server.Client())
	if err != nil {
		t.Fatalf("NewClient() error = %v", err)
	}
	return client
}

// respond returns a handler that writes status and body for every request.
func respond(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		if _, err := w.Write([]byte(body)); err != nil {
			panic(err)
		}
	}
}

type failingTransport struct{}

func (failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("connection reset")
}

func failingClient(t *testing.T) *Client {
	t.Helper()
	client, err := NewClient("https://pve.example.test:8006", &http.Client{Transport: failingTransport{}})
	if err != nil {
		t.Fatalf("NewClient() error = %v", err)
	}
	return client
}

func wantError(t *testing.T, err error, target error, message string) {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want %q", message)
	}
	if !errors.Is(err, target) || err.Error() != message {
		t.Fatalf("error = %q, want %q wrapping %v", err, message, target)
	}
}

func TestNewClientAcceptsHTTPSOrigins(t *testing.T) {
	for _, raw := range []string{"https://pve.example.test:8006", "https://pve.example.test:8006/", "https://pve.example.test:8006/api2/json"} {
		client, err := NewClient(raw, nil)
		if err != nil {
			t.Fatalf("NewClient(%q) error = %v", raw, err)
		}
		if got := client.baseURL.String(); got != "https://pve.example.test:8006/api2/json" {
			t.Fatalf("NewClient(%q) base = %q", raw, got)
		}
	}
}

func TestNewClientRejectsUnsafeURLs(t *testing.T) {
	origin := "invalid Proxmox VE API request: API base URL must be an HTTPS origin"
	cases := map[string]string{
		"http://pve.example.test:8006":           origin,
		"https://":                               origin,
		"https://user:pw@pve.example.test":       origin,
		"https://pve.example.test/?token=x":      origin,
		"https://pve.example.test/?":             origin,
		"https://pve.example.test/#fragment":     origin,
		"://bad":                                 origin,
		"https://pve.example.test/api2/extjs":    "invalid Proxmox VE API request: API base URL path must be /api2/json",
		"https://pve.example.test/api2/json/../": "invalid Proxmox VE API request: API base URL path must be /api2/json",
	}
	for raw, message := range cases {
		_, err := NewClient(raw, nil)
		wantError(t, err, ErrInvalidRequest, message)
	}
}

func TestBoundedHTTPClientSetsTimeoutAndDoesNotModifyCaller(t *testing.T) {
	if got := boundedHTTPClient(nil).Timeout; got != defaultTimeout {
		t.Fatalf("default timeout = %v, want %v", got, defaultTimeout)
	}
	caller := &http.Client{Timeout: 5 * time.Second}
	bounded := boundedHTTPClient(caller)
	if bounded.Timeout != 5*time.Second {
		t.Fatalf("timeout = %v, want caller's 5s", bounded.Timeout)
	}
	if caller.CheckRedirect != nil {
		t.Fatal("caller's client was modified")
	}
	if err := bounded.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("CheckRedirect() = %v, want http.ErrUseLastResponse", err)
	}
}

func TestRequestSendsTokenHeaderAndDoesNotFollowRedirects(t *testing.T) {
	var redirected bool
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			redirected = true
		}
		if got := r.Header.Get("Authorization"); got != "PVEAPIToken="+testToken {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.Header.Get("Accept"); got != "application/json" {
			t.Errorf("Accept = %q", got)
		}
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	})
	_, err := client.ListNodes(context.Background(), testTokenBytes)
	wantError(t, err, ErrRequestFailed, "Proxmox VE API request failed: HTTP status 302")
	if redirected {
		t.Fatal("client followed a redirect")
	}
}

func TestRequestRejectsUnusableInputsBeforeDispatch(t *testing.T) {
	required := "invalid Proxmox VE API request: context, client and API token are required"
	client := newTestClient(t, func(http.ResponseWriter, *http.Request) {
		t.Error("request was dispatched")
	})
	badTokens := []string{"", "secret", "gsc@pve=secret", "gsc@pve!tok=", "gsc@pve!tok=has space", "gsc@pve!tok=a\r\nX-Injected: 1"}
	for _, token := range badTokens {
		_, err := client.ListNodes(context.Background(), []byte(token))
		wantError(t, err, ErrInvalidRequest, required)
	}
	var nilContext context.Context
	_, err := client.ListNodes(nilContext, testTokenBytes)
	wantError(t, err, ErrInvalidRequest, required)
	var nilClient *Client
	_, err = nilClient.ListNodes(context.Background(), testTokenBytes)
	wantError(t, err, ErrInvalidRequest, required)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = client.ListNodes(ctx, testTokenBytes)
	wantError(t, err, ErrRequestFailed, "Proxmox VE API request failed: context canceled")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error %v does not wrap context.Canceled", err)
	}
}

func TestReadStatusClassification(t *testing.T) {
	cases := map[int]struct {
		target  error
		message string
	}{
		http.StatusUnauthorized:        {ErrProviderReject, "Proxmox VE rejected the request: HTTP status 401"},
		http.StatusForbidden:           {ErrProviderReject, "Proxmox VE rejected the request: HTTP status 403"},
		http.StatusRequestTimeout:      {ErrProviderReject, "Proxmox VE rejected the request: HTTP status 408"},
		http.StatusInternalServerError: {ErrRequestFailed, "Proxmox VE API request failed: HTTP status 500"},
		595:                            {ErrRequestFailed, "Proxmox VE API request failed: HTTP status 595"},
	}
	for status, want := range cases {
		client := newTestClient(t, respond(status, `{"data":null}`))
		_, err := client.ListNodes(context.Background(), testTokenBytes)
		wantError(t, err, want.target, want.message)
		var statusErr StatusError
		if !errors.As(err, &statusErr) || int(statusErr) != status {
			t.Fatalf("status %d: error %v does not carry StatusError", status, err)
		}
	}
}

func TestReadTransportFailure(t *testing.T) {
	_, err := failingClient(t).ListNodes(context.Background(), testTokenBytes)
	wantError(t, err, ErrRequestFailed, "Proxmox VE API request failed")
}

func TestReadRejectsMalformedAndOversizedResponses(t *testing.T) {
	oversized := `{"data":[],"pad":"` + strings.Repeat("x", maximumResponseSize) + `"}`
	for name, body := range map[string]string{"not json": `nope`, "no data": `{}`, "null data": `{"data":null}`, "wrong type": `{"data":"x"}`, "oversized": oversized} {
		client := newTestClient(t, respond(http.StatusOK, body))
		_, err := client.ListNodes(context.Background(), testTokenBytes)
		if !errors.Is(err, ErrInvalidResponse) || err.Error() != "invalid Proxmox VE API response" {
			t.Fatalf("%s: error = %v, want ErrInvalidResponse", name, err)
		}
	}
}

func TestStatusErrorText(t *testing.T) {
	if got := StatusError(503).Error(); got != "HTTP status 503" {
		t.Fatalf("StatusError(503) = %q", got)
	}
}
