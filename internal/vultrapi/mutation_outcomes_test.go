package vultrapi

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// These tests run every mutating client method through the ways a provider
// call can go wrong. A call that may have been applied must be reported as
// ErrOutcomeUnknown: any other answer could lead a caller to create a second
// billed VM or to lose track of one. Each test pins the exact error text,
// which also proves that no token, user data or response body is in it.

const (
	unknownText    = "Vultr create outcome is unknown"
	notSentText    = "invalid Vultr API request: context, client, and API credential are required"
	providerDetail = `{"error":"private provider detail"}`
	testScript     = "#!/bin/sh\nexit 0\n"
	newUserData    = "#cloud-config\n{}\n"
)

type mutation struct {
	name string
	call func(context.Context, *Client) error
}

func mutations() []mutation {
	script := StartupScriptRequest{Name: "gsc-script", Type: "boot", Script: []byte(testScript)}
	token := []byte(testToken)
	return []mutation{
		{"CreateInstance", func(ctx context.Context, client *Client) error {
			_, err := client.CreateInstance(ctx, token, testCreateInput())
			return err
		}},
		{"CreateSSHKey", func(ctx context.Context, client *Client) error {
			_, err := client.CreateSSHKey(ctx, token, "gsc-key", testPublicKey)
			return err
		}},
		{"CreateStartupScript", func(ctx context.Context, client *Client) error {
			_, err := client.CreateStartupScript(ctx, token, script)
			return err
		}},
		{"UpdateStartupScript", func(ctx context.Context, client *Client) error {
			return client.UpdateStartupScript(ctx, token, "script-1", script)
		}},
		{"ReplaceInstanceUserData", func(ctx context.Context, client *Client) error {
			return client.ReplaceInstanceUserData(ctx, token, "instance-1", []byte(newUserData))
		}},
	}
}

func transportClient(t *testing.T, transport http.RoundTripper, timeout time.Duration) *Client {
	t.Helper()
	client, err := NewClientAt("https://api.example.invalid/v2", &http.Client{Transport: transport, Timeout: timeout})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// expectOutcome fails unless err wraps want and has exactly the given text.
func expectOutcome(t *testing.T, err, want error, text string) {
	t.Helper()
	if !errors.Is(err, want) || errorText(err) != text {
		t.Fatalf("error = %v, want %q", err, text)
	}
}

func TestMutationStatusOutcomes(t *testing.T) {
	tests := []struct {
		status  int
		headers map[string]string
		unknown bool
		// createPinned marks a status that client_test.go or
		// client_rules_test.go already covers for CreateInstance.
		createPinned bool
	}{
		{status: http.StatusBadRequest, createPinned: true},
		{status: http.StatusUnauthorized},
		{status: http.StatusForbidden},
		{status: http.StatusNotFound},
		{status: http.StatusConflict},
		{status: http.StatusTooManyRequests, createPinned: true},
		{status: http.StatusTooManyRequests, headers: map[string]string{"Retry-After": "0"}},
		{status: http.StatusRequestTimeout, unknown: true, createPinned: true},
		{status: http.StatusInternalServerError, unknown: true, createPinned: true},
		{status: http.StatusBadGateway, unknown: true},
		{status: http.StatusServiceUnavailable, headers: map[string]string{"Retry-After": "0"}, unknown: true},
		{status: http.StatusGatewayTimeout, unknown: true},
		{status: http.StatusSeeOther, headers: map[string]string{"Location": "/v2/elsewhere"}, unknown: true},
		{status: http.StatusTemporaryRedirect, headers: map[string]string{"Location": "/v2/elsewhere"}, unknown: true, createPinned: true},
		{status: http.StatusPermanentRedirect, headers: map[string]string{"Location": "/v2/elsewhere"}, unknown: true},
	}
	for _, mutation := range mutations() {
		for _, test := range tests {
			if test.createPinned && mutation.name == "CreateInstance" {
				continue
			}
			t.Run(fmt.Sprintf("%s/%d %v", mutation.name, test.status, test.headers), func(t *testing.T) {
				client, calls := countingClient(t, func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/v2/elsewhere" {
						return // A followed redirect: the call count fails the test.
					}
					for name, value := range test.headers {
						w.Header().Set(name, value)
					}
					w.WriteHeader(test.status)
					_, _ = io.WriteString(w, providerDetail)
				})
				err := mutation.call(context.Background(), client)
				if test.unknown {
					expectOutcome(t, err, ErrOutcomeUnknown, unknownText)
				} else {
					expectOutcome(t, err, ErrProviderReject, fmt.Sprintf("Vultr rejected the request: HTTP %d", test.status))
					expectOutcome(t, err, StatusError(test.status), err.Error())
				}
				expectCalls(t, calls, 1)
			})
		}
	}
}

// A call that was never sent must say so, and must not reach the provider.
func TestMutationWithCanceledContextIsNotSent(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, mutation := range mutations() {
		t.Run(mutation.name, func(t *testing.T) {
			client, calls := countingClient(t, func(http.ResponseWriter, *http.Request) {})
			expectOutcome(t, mutation.call(canceled, client), ErrInvalidRequest, notSentText)
			expectCalls(t, calls, 0)
		})
	}
}

// The provider holds the request while the caller gives up on it.
func TestMutationInterruptedInFlightIsUnknown(t *testing.T) {
	for _, mutation := range mutations() {
		for name, timeout := range map[string]time.Duration{"canceled": time.Minute, "client timeout": 20 * time.Millisecond} {
			t.Run(mutation.name+"/"+name, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				var calls atomic.Int32
				client := transportClient(t, roundTripFunc(func(request *http.Request) (*http.Response, error) {
					calls.Add(1)
					if name == "canceled" {
						cancel()
					}
					<-request.Context().Done()
					return nil, request.Context().Err()
				}), timeout)
				expectOutcome(t, mutation.call(ctx, client), ErrOutcomeUnknown, unknownText)
				expectCalls(t, &calls, 1)
			})
		}
	}
}

// The provider accepted the call, but its answer broke off or was too large to
// read. Even a complete document before the break proves nothing.
func TestMutationWithUnreadableResponseBodyIsUnknown(t *testing.T) {
	const document = `{"instance":{"id":"instance-1"}}`
	bodies := map[string]func() io.Reader{
		"interrupted": func() io.Reader { return io.MultiReader(strings.NewReader(document), brokenReader{}) },
		"oversized":   func() io.Reader { return strings.NewReader(document + strings.Repeat(" ", maximumResponseSize)) },
	}
	for _, mutation := range mutations() {
		for name, body := range bodies {
			if name == "oversized" && mutation.name == "CreateInstance" {
				continue // TestMutationWithOversizedResponseIsUnknown covers it.
			}
			t.Run(mutation.name+"/"+name, func(t *testing.T) {
				var calls atomic.Int32
				client := transportClient(t, roundTripFunc(func(request *http.Request) (*http.Response, error) {
					calls.Add(1)
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(body()), Request: request}, nil
				}), time.Minute)
				expectOutcome(t, mutation.call(context.Background(), client), ErrOutcomeUnknown, unknownText)
				expectCalls(t, &calls, 1)
			})
		}
	}
}

type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error) {
	return 0, errors.New("connection broke: private provider detail")
}

// Go's transport replays some requests by itself when a reused connection
// drops. This uses real connections to prove a mutation is never replayed.
func TestMutationWithLostReplyOnReusedConnectionIsSentOnce(t *testing.T) {
	for _, http2 := range []bool{false, true} {
		for _, mutation := range mutations() {
			t.Run(fmt.Sprintf("%s/http2=%t", mutation.name, http2), func(t *testing.T) {
				var warmConnection, mutationConnection atomic.Value
				var calls atomic.Int32
				server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodGet {
						warmConnection.Store(r.Proto + " " + r.RemoteAddr)
						_, _ = io.WriteString(w, `{"instance":{"id":"instance-1"}}`)
						return
					}
					calls.Add(1)
					mutationConnection.Store(r.Proto + " " + r.RemoteAddr)
					_, _ = io.Copy(io.Discard, r.Body)
					panic(http.ErrAbortHandler)
				}))
				server.EnableHTTP2 = http2
				server.StartTLS()
				defer server.Close()
				client, err := NewClientAt(server.URL, server.Client())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := client.GetInstance(context.Background(), []byte(testToken), "instance-1"); err != nil {
					t.Fatal(err)
				}
				expectOutcome(t, mutation.call(context.Background(), client), ErrOutcomeUnknown, unknownText)
				expectCalls(t, &calls, 1)
				if warmConnection.Load() != mutationConnection.Load() {
					t.Fatalf("mutation used connection %v, want the reused %v", mutationConnection.Load(), warmConnection.Load())
				}
			})
		}
	}
}

// A refused connection never reached Vultr, but the client cannot always tell
// that from a lost reply, so it reports the cautious answer.
func TestMutationWithRefusedConnectionIsUnknown(t *testing.T) {
	server := httptest.NewTLSServer(http.NotFoundHandler())
	client, err := NewClientAt(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	server.Close()
	for _, mutation := range mutations() {
		t.Run(mutation.name, func(t *testing.T) {
			expectOutcome(t, mutation.call(context.Background(), client), ErrOutcomeUnknown, unknownText)
		})
	}
}

// A 2xx whose body does not prove what was created leaves the outcome unknown.
func TestCreateWithUnprovenSuccessBodyIsUnknown(t *testing.T) {
	encoded := base64.StdEncoding.EncodeToString([]byte(testScript))
	keyBody := func(id, name, key string) string {
		return fmt.Sprintf(`{"ssh_key":{"id":%q,"name":%q,"ssh_key":%q}}`, id, name, key)
	}
	scriptBody := func(id, name, kind, script string) string {
		return fmt.Sprintf(`{"startup_script":{"id":%q,"name":%q,"type":%q,"script":%q}}`, id, name, kind, script)
	}
	valid := map[string]string{
		"CreateInstance":      `{"instance":{"id":"instance-1"}}`,
		"CreateSSHKey":        keyBody("key-1", "gsc-key", testPublicKey),
		"CreateStartupScript": scriptBody("script-1", "gsc-script", "boot", encoded),
	}
	specific := map[string]map[string]string{
		"CreateInstance": {"unsafe ID": `{"instance":{"id":"../instance-1"}}`},
		"CreateSSHKey": {
			"empty":         "",
			"missing ID":    keyBody("", "gsc-key", testPublicKey),
			"another name":  keyBody("key-1", "other-key", testPublicKey),
			"another key":   keyBody("key-1", "gsc-key", "ssh-ed25519 AAAAother"),
			"key type only": keyBody("key-1", "gsc-key", "ssh-ed25519"),
		},
		"CreateStartupScript": {
			"empty":             "",
			"missing ID":        scriptBody("", "gsc-script", "boot", encoded),
			"another name":      scriptBody("script-1", "other-script", "boot", encoded),
			"another type":      scriptBody("script-1", "gsc-script", "pxe", encoded),
			"another script":    scriptBody("script-1", "gsc-script", "boot", "b3RoZXI="),
			"undecodable value": scriptBody("script-1", "gsc-script", "boot", "%%"),
		},
	}
	for _, mutation := range mutations() {
		body, creates := valid[mutation.name]
		if !creates {
			continue
		}
		if err := mutation.call(context.Background(), staticClient(t, body)); err != nil {
			t.Fatalf("%s with a valid body: %v", mutation.name, err)
		}
		bodies := map[string]string{
			"truncated": body[:len(body)-1], "not JSON": "<html>private provider detail</html>",
			"null": "null", "second document": body + body,
		}
		for name, value := range specific[mutation.name] {
			bodies[name] = value
		}
		for name, value := range bodies {
			t.Run(mutation.name+"/"+name, func(t *testing.T) {
				expectOutcome(t, mutation.call(context.Background(), staticClient(t, value)), ErrOutcomeUnknown, unknownText)
			})
		}
	}
}

// The client leaves the label check to its caller, which reconciles when the
// labels differ, so it must hand over the label Vultr actually returned.
func TestCreateInstanceReturnsTheLabelVultrReported(t *testing.T) {
	client := staticClient(t, `{"instance":{"id":"instance-9","label":"another-label"}}`)
	instance, err := client.CreateInstance(context.Background(), []byte(testToken), testCreateInput())
	if err != nil || instance.ID != "instance-9" || instance.Label != "another-label" {
		t.Fatalf("CreateInstance = %+v, %v", instance, err)
	}
}

// Once the PATCH was accepted, nothing the confirming read returns may make
// the replacement look rejected or never sent.
func TestReplaceInstanceUserDataWithFailedReadBackIsUnknown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	confirmed := fmt.Sprintf(`{"user_data":{"data":%s}}`, strconv.Quote(base64.StdEncoding.EncodeToString([]byte(newUserData))))
	tests := []struct {
		name       string
		status     int
		body       string
		afterPatch func()
		wantCalls  int32
	}{
		{name: "unauthorized", status: http.StatusUnauthorized, body: providerDetail, wantCalls: 2},
		{name: "not found", status: http.StatusNotFound, body: providerDetail, wantCalls: 2},
		{name: "rate limited", status: http.StatusTooManyRequests, body: providerDetail, wantCalls: 2},
		{name: "server error", status: http.StatusBadGateway, body: providerDetail, wantCalls: 2},
		{name: "empty", status: http.StatusOK, wantCalls: 2},
		{name: "truncated", status: http.StatusOK, body: confirmed[:len(confirmed)-1], wantCalls: 2},
		{name: "missing data", status: http.StatusOK, body: `{"user_data":{}}`, wantCalls: 2},
		{name: "oversized", status: http.StatusOK, body: strings.Repeat(" ", maximumResponseSize) + confirmed, wantCalls: 2},
		// Last, because it cancels the context the cases share.
		{name: "canceled after the PATCH", status: http.StatusOK, body: confirmed, afterPatch: cancel, wantCalls: 1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client, calls := countingClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPatch {
					w.WriteHeader(http.StatusAccepted)
					if test.afterPatch != nil {
						test.afterPatch()
					}
					return
				}
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, test.body)
			})
			err := client.ReplaceInstanceUserData(ctx, []byte(testToken), "instance-1", []byte(newUserData))
			expectOutcome(t, err, ErrOutcomeUnknown, unknownText)
			expectCalls(t, calls, test.wantCalls)
		})
	}
}
