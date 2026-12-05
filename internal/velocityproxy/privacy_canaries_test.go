package velocityproxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Requirements (protocol/conformance/requirements.md, Proxy routing and
// player transfer): transfer messages and logs expose no player UUIDs,
// account names, IP addresses or chat; Go vectors use synthetic canaries in
// requests, protocol-error messages and details, and diagnostic logs, and a
// schema-valid leak still fails the privacy case.
// Vector: velocity-transfer-privacy-canaries.json.
//
// These tests run the real adapter, through the capability registry, against
// the real HTTP bridge client. The bridge puts the vector's canaries wherever
// a Velocity proxy could put player data: extra response fields, failure
// reasons and error bodies.

type privacyCanaries struct {
	probes            []string
	name, uuid, ip    string
	chat              string
	leakyRequest      json.RawMessage
	leakyRequestProbe string
}

func loadPrivacyCanaries(t *testing.T) privacyCanaries {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "protocol", "conformance", "test-vectors", "velocity-transfer-privacy-canaries.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vector struct {
		Input struct {
			Probes      []string `json:"privacy_probes"`
			Evaluations []struct {
				CaseID  string          `json:"case_id"`
				Request json.RawMessage `json:"request"`
			} `json:"evaluations"`
		} `json:"input"`
	}
	if err := json.Unmarshal(raw, &vector); err != nil {
		t.Fatal(err)
	}
	c := privacyCanaries{probes: vector.Input.Probes}
	for _, probe := range c.probes {
		c.assign(probe)
	}
	for _, evaluation := range vector.Input.Evaluations {
		if evaluation.CaseID == "request-field-leak" {
			c.leakyRequest = evaluation.Request
		}
	}
	if !c.complete() {
		t.Fatalf("vector is missing a name, UUID, IP or chat probe, or the request-field-leak case: %+v", c)
	}
	c.leakyRequestProbe = c.name
	return c
}

// complete reports whether the vector supplied every probe kind and the
// request-field-leak case.
func (c privacyCanaries) complete() bool {
	for _, probe := range []string{c.name, c.uuid, c.ip, c.chat} {
		if probe == "" {
			return false
		}
	}
	return c.leakyRequest != nil
}

// leakFields is a JSON fragment that carries every probe as player data.
func (c privacyCanaries) leakFields() string {
	return fmt.Sprintf(`"player_name":%q,"player_uuid":%q,"remote_address":%q,"last_chat":%q`, c.name, c.uuid, c.ip, c.chat)
}

func (c *privacyCanaries) assign(probe string) {
	switch {
	case strings.Contains(probe, "name"):
		c.name = probe
	case strings.Contains(probe, "uuid"):
		c.uuid = probe
	case strings.Contains(probe, "ip-address"):
		c.ip = probe
	case strings.Contains(probe, "chat"):
		c.chat = probe
	}
}

// requireNoCanary fails if any probe occurs in text.
func (c privacyCanaries) requireNoCanary(t *testing.T, where, text string) {
	t.Helper()
	for _, probe := range c.probes {
		if strings.Contains(text, probe) {
			t.Errorf("%s contains the privacy probe %q: %s", where, probe, text)
		}
	}
}

// canaryBridge is a Velocity bridge whose every reply carries player data.
// It records each request the adapter sends.
type canaryBridge struct {
	c    privacyCanaries
	mu   sync.Mutex
	sent []string
}

type bridgeReply struct {
	status int
	body   string
}

// transferReplies gives each session a different transfer reply.
func (b *canaryBridge) transferReplies() map[string]bridgeReply {
	c := b.c
	leak := c.leakFields()
	errorBody := fmt.Sprintf(`{"error":{"code":"transfer_failed","message":"%s (%s) at %s said %s"}}`, c.name, c.uuid, c.ip, c.chat)
	return map[string]bridgeReply{
		"s-ok":      {http.StatusOK, `{"outcome":"transferred",` + leak + `}`},
		"s-failed":  {http.StatusOK, fmt.Sprintf(`{"outcome":"failed","reason":"kicked %s from %s: %s",%s}`, c.name, c.ip, c.chat, leak)},
		"s-refused": {http.StatusForbidden, errorBody},
		"s-error":   {http.StatusInternalServerError, errorBody},
		"s-garbled": {http.StatusOK, fmt.Sprintf(`{"outcome":%q}`, c.name)},
	}
}

func (b *canaryBridge) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		body = []byte("<unreadable request body>")
	}
	b.mu.Lock()
	b.sent = append(b.sent, r.Method+" "+r.URL.String()+" "+string(body))
	b.mu.Unlock()
	reply := b.reply(r.URL.Path)
	w.WriteHeader(reply.status)
	_, _ = io.WriteString(w, reply.body) // A failed write fails the adapter call, which the test then reports.
}

func (b *canaryBridge) reply(path string) bridgeReply {
	c := b.c
	leak := c.leakFields()
	session, isSession := strings.CutPrefix(path, "/v1/sessions/")
	switch {
	case path == "/v1/backends/paper-main":
		players := fmt.Sprintf(`,"players":[{"name":%q,"uuid":%q,"address":%q}]}`, c.name, c.uuid, c.ip)
		return bridgeReply{http.StatusOK, strings.TrimSuffix(registeredBackendJSON, "}") + players}
	case path == "/v1/cohorts/cohort-001":
		return bridgeReply{http.StatusOK, `{"cohort_id":"cohort-001","session_ids":["s-ok"],"observed_at":"2026-11-07T10:00:00Z",` + leak + `}`}
	case isSession && strings.HasSuffix(session, "/transfer"):
		return b.transferReplies()[strings.TrimSuffix(session, "/transfer")]
	case isSession:
		return bridgeReply{http.StatusOK, fmt.Sprintf(`{"session_id":%q,"state":"connected","backend_id":"velocity-lobby","waiting_cohort_id":"cohort-001","observed_at":"2026-11-07T10:00:00Z",%s}`, session, leak)}
	}
	return bridgeReply{http.StatusNotFound, `{"error":{"code":"not_found","message":"` + c.chat + `"}}`}
}

// captureLogs sends the standard and structured loggers to one buffer for
// the rest of the test.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buffer bytes.Buffer
	previousWriter, previousFlags, previousDefault := log.Writer(), log.Flags(), slog.Default()
	log.SetOutput(&buffer)
	slog.SetDefault(slog.New(slog.NewTextHandler(&buffer, nil)))
	t.Cleanup(func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
		slog.SetDefault(previousDefault)
	})
	return &buffer
}

type privacyInvocation struct {
	capability string
	input      any
}

func privacyInvocations() []privacyInvocation {
	return []privacyInvocation{
		{"integration.velocity.players.transfer", transferInput("s-ok", "s-failed", "s-refused", "s-error", "s-garbled")},
		{"integration.proxy.session.inspect", sessionInput{ProxyInstanceRef: proxyInstance, ProxySessionID: "s-ok", MaximumObservationAgeSeconds: 30}},
		{"integration.proxy.cohort.inspect", cohortInput{ProxyInstanceRef: proxyInstance, WaitingCohortID: "cohort-001", MaximumSessions: 10, MaximumObservationAgeSeconds: 30}},
		{"integration.proxy.backend.players.inspect", playersInput{Target: target, MaximumAgeSeconds: 30}},
	}
}

func TestPrivacyCanariesFromTheProxyNeverReachResultsErrorsOrLogs(t *testing.T) {
	canaries := loadPrivacyCanaries(t)
	logs := captureLogs(t)
	fake := &canaryBridge{c: canaries}
	h := newHarness(t)
	h.adapter.bridge = newTestBridge(t, fake.serve)

	outputs := map[string]map[string]any{}
	for _, call := range privacyInvocations() {
		response, output, err := h.invoke(call.capability, call.input)
		if err != nil {
			t.Fatalf("%s: %v", call.capability, err)
		}
		encoded, err := json.Marshal(response)
		if err != nil {
			t.Fatal(err)
		}
		canaries.requireNoCanary(t, call.capability+" response", string(encoded))
		outputs[call.capability] = output
	}
	requireCanaryRepliesWereUsed(t, outputs)
	canaries.requireNoCanary(t, "diagnostic logs", logs.String())
	fake.mu.Lock()
	defer fake.mu.Unlock()
	canaries.requireNoCanary(t, "requests to the bridge", strings.Join(fake.sent, "\n"))
}

// requireCanaryRepliesWereUsed proves the adapter acted on the canary-laden
// replies instead of discarding them, so the absence checks mean something.
func requireCanaryRepliesWereUsed(t *testing.T, outputs map[string]map[string]any) {
	t.Helper()
	want := map[string]string{"s-ok": "transferred", "s-failed": "failed", "s-refused": "failed", "s-error": "outcome_unknown", "s-garbled": "outcome_unknown"}
	got := resultsByID(t, outputs["integration.velocity.players.transfer"])
	for id, outcome := range want {
		if got[id]["outcome"] != outcome {
			t.Errorf("transfer %s: outcome = %v, want %s", id, got[id]["outcome"], outcome)
		}
	}
	checks := map[string][2]string{
		"integration.proxy.session.inspect":         {"connection_state", "connected"},
		"integration.proxy.cohort.inspect":          {"observation_state", "observed"},
		"integration.proxy.backend.players.inspect": {"observation_state", "observed"},
	}
	for capability, field := range checks {
		if outputs[capability][field[0]] != field[1] {
			t.Errorf("%s: %s = %v, want %s", capability, field[0], outputs[capability][field[0]], field[1])
		}
	}
}

func TestTransferRequestCarryingPlayerDataIsRefusedWithoutEchoingIt(t *testing.T) {
	canaries := loadPrivacyCanaries(t)
	logs := captureLogs(t)
	h := newHarness(t)
	if !bytes.Contains(canaries.leakyRequest, []byte(canaries.leakyRequestProbe)) {
		t.Fatalf("the request-field-leak case does not carry %q", canaries.leakyRequestProbe)
	}
	response, _, err := h.invoke("integration.velocity.players.transfer", canaries.leakyRequest)
	if err == nil {
		t.Fatal("a transfer request with a player account name was accepted")
	}
	encoded, marshalErr := json.Marshal(response)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	canaries.requireNoCanary(t, "refusal response", string(encoded))
	canaries.requireNoCanary(t, "refusal error", err.Error())
	canaries.requireNoCanary(t, "diagnostic logs", logs.String())
	if len(h.bridge.transfers) != 0 {
		t.Fatalf("the refused request moved sessions %v", h.bridge.transfers)
	}
}
