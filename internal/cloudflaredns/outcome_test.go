package cloudflaredns

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

type replyCase struct {
	name    string
	applied bool
	reply   func(*http.Request) (*http.Response, error)
}

// refusals are replies that prove Cloudflare did not apply the request.
var refusals = []replyCase{
	{"400", false, replyStatus(http.StatusBadRequest)},
	{"401", false, replyStatus(http.StatusUnauthorized)},
	{"403", false, replyStatus(http.StatusForbidden)},
	{"404", false, replyStatus(http.StatusNotFound)},
	{"409", false, replyStatus(http.StatusConflict)},
	{"429 with Retry-After", false, replyStatus(http.StatusTooManyRequests)},
	{"429 without Retry-After", false, func(request *http.Request) (*http.Response, error) {
		response, err := replyStatus(http.StatusTooManyRequests)(request)
		response.Header.Del("Retry-After")
		return response, err
	}},
}

// ambiguousReplies do not say whether Cloudflare applied the request.
var ambiguousReplies = []replyCase{
	{"connection failed", false, transportFailure},
	{"reply lost", true, transportFailure},
	{"timeout", true, untilTimeout},
	{"408", true, replyStatus(http.StatusRequestTimeout)},
	{"500", true, replyStatus(http.StatusInternalServerError)},
	{"503", true, replyStatus(http.StatusServiceUnavailable)},
	{"302 redirect", true, replyStatus(http.StatusFound)},
	{"307 redirect", true, replyStatus(http.StatusTemporaryRedirect)},
	{"empty 200", true, replyWith(http.StatusOK, "")},
	{"204", true, replyWith(http.StatusNoContent, "")},
	{"truncated 200", true, replyWith(http.StatusOK, `{"success":true,"result":{`)},
	{"interrupted 200", true, interruptedBody},
	{"malformed 200", true, replyWith(http.StatusOK, "<html>"+bodyCanary)},
	{"oversized 200", true, replyWith(http.StatusOK, `{"success":true,"result":{}}`+strings.Repeat(" ", maxResponseBytes))},
	{"unsuccessful 200", true, replyWith(http.StatusOK, `{"success":false,"errors":[{"message":"`+bodyCanary+`"}],"result":null}`)},
}

// runChange makes the change with one injected reply. It also checks that the
// adapter stopped at the failed call, without a retry or a followed redirect.
func runChange(t *testing.T, c change, injected replyCase) (adapter.InvokeResponse, map[string]any) {
	t.Helper()
	h, input := c.start(t)
	want := 1
	if c.call == 2 || c.name == "create then delete" {
		want = 2
	}
	transport := h.inject(fault{method: c.method, call: c.call, applied: injected.applied, reply: injected.reply})
	if injected.name == "timeout" {
		h.expireCall(transport, 1+want)
	}
	response, output := h.mustInvoke(c.capability, input)
	if transport.mutations() != want || transport.calls[http.MethodGet] != 1 {
		t.Fatalf("calls = %v, want %d changes after one read", transport.calls, want)
	}
	return response, output
}

func TestFirstChangeOutcome(t *testing.T) {
	for _, c := range firstCalls {
		state := "present"
		if len(c.existing) == 0 {
			state = "absent"
		}
		for _, refusal := range refusals {
			t.Run(c.name+"/"+refusal.name, func(t *testing.T) {
				response, output := runChange(t, c, refusal)
				expectReason(t, response, output, "rejected", state, "provider_rejected")
			})
		}
		for _, ambiguous := range ambiguousReplies {
			t.Run(c.name+"/"+ambiguous.name, func(t *testing.T) {
				response, output := runChange(t, c, ambiguous)
				expectReason(t, response, output, "outcome_unknown", "unknown", "provider_outcome_unknown")
			})
		}
	}
}

// A refused call after a successful one leaves a partial change, so it is
// never a rejection.
func TestLaterChangeFailureIsUnknown(t *testing.T) {
	for _, c := range laterCalls {
		for _, reply := range append(append([]replyCase(nil), refusals...), ambiguousReplies...) {
			t.Run(c.name+"/"+reply.name, func(t *testing.T) {
				response, output := runChange(t, c, reply)
				expectReason(t, response, output, "outcome_unknown", "unknown", "provider_outcome_unknown")
			})
		}
	}
}

// unreadable are list replies that do not show the record's state.
var unreadable = append([]replyCase{
	{"403", false, replyStatus(http.StatusForbidden)},
	{"null result", false, replyWith(http.StatusOK, `{"success":true,"errors":[],"result":null}`)},
	{"missing result", false, replyWith(http.StatusOK, `{"success":true,"errors":[]}`)},
	{"object result", false, replyWith(http.StatusOK, `{"success":true,"errors":[],"result":{}}`)},
	{"incomplete page", false, replyWith(http.StatusOK, `{"success":true,"errors":[],"result":[],"result_info":{"total_count":1}}`)},
	{"another record's name", false, replyWith(http.StatusOK,
		`{"success":true,"result":[{"id":"`+testZoneID+`","type":"A","name":"www.example.com","content":"203.0.113.20","ttl":60}]}`)},
	{"another record type", false, replyWith(http.StatusOK,
		`{"success":true,"result":[{"id":"`+testZoneID+`","type":"TXT","name":"`+backendName+`","content":"203.0.113.20","ttl":60}]}`)},
}, ambiguousReplies...)

func TestUnreadableRecordBeforeAChange(t *testing.T) {
	for _, c := range firstCalls {
		for _, reply := range unreadable {
			t.Run(c.name+"/"+reply.name, func(t *testing.T) {
				h, input := c.start(t)
				transport := h.inject(fault{method: http.MethodGet, call: 1, reply: reply.reply})
				if reply.name == "timeout" {
					h.expireCall(transport, 1)
				}
				response, output := h.mustInvoke(c.capability, input)
				expectReason(t, response, output, "rejected", "unknown", "provider_unavailable")
				if transport.mutations() != 0 {
					t.Fatalf("changed an unread record: %v", transport.calls)
				}
			})
		}
	}
}

func TestUnreadableRecordAfterAChange(t *testing.T) {
	for _, c := range firstCalls {
		for _, reply := range unreadable {
			t.Run(c.name+"/"+reply.name, func(t *testing.T) {
				h, input := c.start(t)
				transport := h.inject(fault{method: http.MethodGet, call: 2, reply: reply.reply})
				if reply.name == "timeout" {
					h.expireCall(transport, 3)
				}
				response, output := h.mustInvoke(c.capability, input)
				expectReason(t, response, output, "accepted", "unknown", "confirmation_unavailable")
			})
		}
	}
}

// invokeDirect calls the adapter without the registry, which would refuse an
// already canceled context itself.
func (h *harness) invokeDirect(ctx context.Context, capability string, input any) (adapter.InvokeResponse, map[string]any) {
	h.t.Helper()
	response, err := h.impl.Invoke(ctx, h.request(capability, input))
	if err != nil {
		h.t.Fatal(err)
	}
	var output map[string]any
	if err := json.Unmarshal(response.Result.Output, &output); err != nil {
		h.t.Fatal(err)
	}
	return response, output
}

func TestCancellation(t *testing.T) {
	type want struct{ outcome, state, reason string }
	unavailable := want{"rejected", "unknown", "provider_unavailable"}
	unknown := want{"outcome_unknown", "unknown", "provider_outcome_unknown"}
	cases := []struct {
		name      string
		method    string
		call      int
		during    bool
		want      want
		mutations int
	}{
		{"during the first read", http.MethodGet, 1, true, unavailable, 0},
		{"after the first read", http.MethodGet, 1, false, unknown, 0},
		{"during the first change", http.MethodDelete, 1, true, unknown, 1},
		{"between two changes", http.MethodDelete, 1, false, unknown, 1},
		{"before the read-back", http.MethodDelete, 2, false, want{"accepted", "unknown", "confirmation_unavailable"}, 2},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			h, input := laterCalls[3].start(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			injected := fault{}
			if test.during {
				injected = fault{method: test.method, call: test.call, applied: true, reply: func(request *http.Request) (*http.Response, error) {
					cancel()
					return untilTimeout(request)
				}}
			}
			transport := h.inject(injected)
			transport.after = func(method string, call int) {
				if method == test.method && call == test.call {
					// Cancel only once the reply has been read in full.
					h.impl.credentials = cancelNextUse{cancel: cancel}
				}
			}
			response, output := h.invokeDirect(ctx, deleteCapability, input)
			expectReason(t, response, output, test.want.outcome, test.want.state, test.want.reason)
			if len(h.fake.mutations) != test.mutations {
				t.Fatalf("mutations = %v, want %d", h.fake.mutations, test.mutations)
			}
		})
	}
	t.Run("before any call", func(t *testing.T) {
		h, input := laterCalls[3].start(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		response, output := h.invokeDirect(ctx, deleteCapability, input)
		expectReason(t, response, output, "rejected", "unknown", "provider_unavailable")
		if h.fake.requests != 0 {
			t.Fatalf("canceled call reached Cloudflare %d times", h.fake.requests)
		}
	})
}

// cancelNextUse cancels the invocation when the token is next needed, which
// is just before the next Cloudflare call.
type cancelNextUse struct{ cancel context.CancelFunc }

func (c cancelNextUse) WithCredential(_ string, use func([]byte) error) error {
	c.cancel()
	return use([]byte(testToken))
}

type missingCredential struct{}

func (missingCredential) WithCredential(string, func([]byte) error) error {
	return errors.New("credential is unavailable")
}

// The token is read again for each call, so it can disappear between them.
// Nothing is sent without it, but an earlier change stands.
func TestCredentialLostBetweenCalls(t *testing.T) {
	cases := []struct {
		name                   string
		change                 change
		lostAfter              string
		outcome, state, reason string
	}{
		{"before the first create", firstCalls[0], http.MethodGet, "rejected", "absent", "provider_rejected"},
		{"before the first delete", firstCalls[2], http.MethodGet, "rejected", "present", "provider_rejected"},
		{"after a create", laterCalls[1], http.MethodPost, "outcome_unknown", "unknown", "provider_outcome_unknown"},
		{"after a delete", laterCalls[3], http.MethodDelete, "outcome_unknown", "unknown", "provider_outcome_unknown"},
		{"before the read-back", firstCalls[0], http.MethodPost, "accepted", "unknown", "confirmation_unavailable"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			h, input := test.change.start(t)
			h.inject(fault{}).after = func(method string, _ int) {
				if method == test.lostAfter {
					h.impl.credentials = missingCredential{}
				}
			}
			response, output := h.mustInvoke(test.change.capability, input)
			expectReason(t, response, output, test.outcome, test.state, test.reason)
		})
	}
}

// Someone else adds a record between the adapter's read and its change. The
// adapter leaves that record alone and does not confirm.
func TestConcurrentRecordIsKeptAndNotConfirmed(t *testing.T) {
	want := map[string][]string{
		"create":     {"198.51.100.7/60/false", "203.0.113.20/60/false"},
		"change TTL": {"198.51.100.7/60/false", "203.0.113.20/60/false"},
		"delete":     {"198.51.100.7/60/false"},
	}
	for _, c := range firstCalls {
		t.Run(c.name, func(t *testing.T) {
			h, input := c.start(t)
			h.inject(fault{}).before = func(method string, _ int) {
				if method == c.method {
					h.fake.mu.Lock()
					defer h.fake.mu.Unlock()
					h.fake.add(backendName, "A", "198.51.100.7", 60, false)
				}
			}
			response, output := h.mustInvoke(c.capability, input)
			expectReason(t, response, output, "accepted", "present", "postcondition_not_observed")
			got := h.fake.values(backendName, "A")
			sort.Strings(got)
			if !reflect.DeepEqual(got, want[c.name]) {
				t.Fatalf("records = %v, want %v", got, want[c.name])
			}
		})
	}
}

func TestOtherRecordsInTheZoneAreNotChanged(t *testing.T) {
	for _, c := range append(append([]change(nil), firstCalls...), laterCalls...) {
		t.Run(c.name, func(t *testing.T) {
			h, input := c.start(t)
			h.fake.add("www.example.com", "A", "203.0.113.20", 300, false)
			h.fake.add(backendName, "AAAA", "2001:db8::20", 300, false)
			response, output := h.mustInvoke(c.capability, input)
			if output["request_outcome"] != "confirmed" || response.Result.Outcome != adapter.OutcomeCompleted {
				t.Fatalf("change was not confirmed: %v", output)
			}
			if got := h.fake.values("www.example.com", "A"); !reflect.DeepEqual(got, []string{"203.0.113.20/300/false"}) {
				t.Fatalf("another name changed: %v", got)
			}
			if got := h.fake.values(backendName, "AAAA"); !reflect.DeepEqual(got, []string{"2001:db8::20/300/false"}) {
				t.Fatalf("another record type changed: %v", got)
			}
		})
	}
}

// Go's transport repeats some requests by itself when a reused connection
// closes. It must not repeat a DNS change: the first copy may have been
// applied, and the reply to a second one would describe the wrong request.
func TestTransportDoesNotReplayAChange(t *testing.T) {
	for _, c := range firstCalls {
		t.Run(c.name, func(t *testing.T) {
			h, input := c.start(t)
			var (
				mu       sync.Mutex
				readFrom string
				changes  []string
			)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					mu.Lock()
					readFrom = r.RemoteAddr
					mu.Unlock()
					h.fake.ServeHTTP(w, r)
					return
				}
				h.fake.ServeHTTP(httptest.NewRecorder(), r)
				mu.Lock()
				changes = append(changes, r.RemoteAddr)
				mu.Unlock()
				panic(http.ErrAbortHandler) // closes the connection without a reply
			}))
			defer server.Close()
			h.impl.client.base = server.URL + "/client/v4"
			h.impl.client.http.Transport = &http.Transport{}
			defer h.impl.client.http.CloseIdleConnections()

			response, output := h.mustInvoke(c.capability, input)
			expectReason(t, response, output, "outcome_unknown", "unknown", "provider_outcome_unknown")
			mu.Lock()
			defer mu.Unlock()
			if len(changes) != 1 || changes[0] != readFrom {
				t.Fatalf("changes came from %v, want one on the reused connection %s", changes, readFrom)
			}
		})
	}
}
