package velocityproxy

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

// TestTransferRefusesMalformedSessionListsBeforeCallingTheProxy pins the
// adapter's own session-list checks. The registry rejects these lists
// against the request schema first, so the adapter is called directly to
// prove its defence in depth.
func TestTransferRefusesMalformedSessionListsBeforeCallingTheProxy(t *testing.T) {
	const (
		badCount  = "transfer request must name between 1 and 100 sessions"
		badUnique = "transfer session IDs must be unique and non-empty"
	)
	tooMany := make([]string, maxSessionsPerTransfer+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("s-%03d", i)
	}
	cases := map[string]struct {
		ids  []string
		want string
	}{
		"no sessions":       {nil, badCount},
		"empty list":        {[]string{}, badCount},
		"over the limit":    {tooMany, badCount},
		"duplicate session": {[]string{"s-1", "s-2", "s-1"}, badUnique},
		"blank session":     {[]string{"s-1", ""}, badUnique},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.bridge.backends["paper-main"] = registered(instance, true)
			raw := mustJSON(t, transferInput(test.ids...))
			_, err := h.adapter.Invoke(context.Background(), adapter.InvokeRequest{ID: "r", Params: adapter.InvokeParams{Capability: "integration.velocity.players.transfer", Input: raw}})
			if err == nil || err.Error() != test.want {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
			if _, _, err := h.invoke("integration.velocity.players.transfer", transferInput(test.ids...)); err == nil {
				t.Fatal("the registry accepted a request the schema forbids")
			}
			if len(h.bridge.actions) != 0 || len(h.bridge.transfers) != 0 {
				t.Fatalf("proxy was called: actions %v transfers %v", h.bridge.actions, h.bridge.transfers)
			}
		})
	}
}

// TestTransferAcceptsExactlyTheSessionLimit pins the inclusive upper bound:
// 100 sessions are inspected one by one and each gets one result.
func TestTransferAcceptsExactlyTheSessionLimit(t *testing.T) {
	h := newHarness(t)
	h.bridge.backends["paper-main"] = registered(instance, true)
	ids := make([]string, maxSessionsPerTransfer)
	for i := range ids {
		ids[i] = fmt.Sprintf("s-%03d", i)
	}
	_, output := h.mustInvoke("integration.velocity.players.transfer", transferInput(ids...))
	if output["requested_count"] != float64(maxSessionsPerTransfer) {
		t.Fatalf("requested_count = %v", output["requested_count"])
	}
	if counts := output["outcome_counts"].(map[string]any); counts["disconnected"] != float64(maxSessionsPerTransfer) {
		t.Fatalf("unknown sessions must each report disconnected: %v", counts)
	}
	if len(h.bridge.transfers) != 0 {
		t.Fatalf("transfers attempted for disconnected sessions: %v", h.bridge.transfers)
	}
}

// TestTransferRejectsUnboundOrInvalidReadinessThroughTheRegistry covers the
// readiness cases that TestTransferRefusesUnsafeBatches does not: another
// server, another environment, a future observation, and an invalid window.
// Every session is rejected and the proxy never moves a player.
func TestTransferRejectsUnboundOrInvalidReadinessThroughTheRegistry(t *testing.T) {
	cases := map[string]struct {
		mutate   func(*ReadinessAssertion)
		code     string
		category string
	}{
		"other server":      {func(a *ReadinessAssertion) { a.ServerID = "minecraft-other" }, "readiness_assertion_mismatch", "safety_blocked"},
		"other environment": {func(a *ReadinessAssertion) { a.EnvironmentID = "production" }, "readiness_assertion_mismatch", "safety_blocked"},
		"not yet valid": {func(a *ReadinessAssertion) {
			a.ObservedAt, a.ExpiresAt = testNow.Add(time.Second), testNow.Add(time.Hour)
		}, "readiness_assertion_not_yet_valid", "safety_blocked"},
		"empty window": {func(a *ReadinessAssertion) { a.ExpiresAt = a.ObservedAt }, "readiness_assertion_invalid", "validation"},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.bridge.backends["paper-main"] = registered(instance, true)
			h.connect("s-1", "velocity-lobby", "cohort-001")
			h.connect("s-2", "velocity-lobby", "cohort-001")
			request := transferInput("s-1", "s-2")
			test.mutate(&request.ReadinessAssertion)
			_, output := h.mustInvoke("integration.velocity.players.transfer", request)
			for id, result := range resultsByID(t, output) {
				problem := resultError(result)
				if result["outcome"] != "rejected" || problem["code"] != test.code || problem["category"] != test.category {
					t.Errorf("%s: got %v, want rejected %s/%s", id, result, test.code, test.category)
				}
			}
			if counts := output["outcome_counts"].(map[string]any); counts["rejected"] != float64(2) {
				t.Fatalf("outcome_counts = %v", counts)
			}
			if len(h.bridge.transfers) != 0 || len(h.bridge.actions) != 0 {
				t.Fatalf("proxy was called: actions %v transfers %v", h.bridge.actions, h.bridge.transfers)
			}
		})
	}
}

// resultError returns a per-session result's error object, or nil when the
// result has none, so a missing error fails the comparison instead of
// panicking.
func resultError(result map[string]any) map[string]any {
	problem, _ := result["error"].(map[string]any)
	return problem
}

// clockAdvancingBridge moves the adapter clock forward after every transfer,
// so a readiness assertion can expire part way through a batch.
type clockAdvancingBridge struct {
	*fakeBridge
	clock *time.Time
	step  time.Duration
}

func (b clockAdvancingBridge) TransferSession(ctx context.Context, id, destination string) error {
	err := b.fakeBridge.TransferSession(ctx, id, destination)
	*b.clock = b.clock.Add(b.step)
	return err
}

// TestTransferRechecksReadinessBeforeEachMove proves that a readiness
// assertion that expires during a batch stops every later move: the first
// session moves, the rest are rejected without a proxy call.
func TestTransferRechecksReadinessBeforeEachMove(t *testing.T) {
	h := newHarness(t)
	clock := testNow
	h.adapter.now = func() time.Time { return clock }
	h.adapter.bridge = clockAdvancingBridge{fakeBridge: h.bridge, clock: &clock, step: 5 * time.Second}
	h.bridge.backends["paper-main"] = registered(instance, true)
	for _, id := range []string{"s-1", "s-2", "s-3"} {
		h.connect(id, "velocity-lobby", "cohort-001")
	}
	request := transferInput("s-1", "s-2", "s-3")
	request.ReadinessAssertion = readiness(testNow.Add(5 * time.Second))

	_, output := h.mustInvoke("integration.velocity.players.transfer", request)
	got := resultsByID(t, output)
	if got["s-1"]["outcome"] != "transferred" {
		t.Fatalf("s-1 = %v, want transferred while readiness was current", got["s-1"])
	}
	for _, id := range []string{"s-2", "s-3"} {
		if got[id]["outcome"] != "rejected" || resultError(got[id])["code"] != "readiness_assertion_expired" {
			t.Errorf("%s = %v, want rejected readiness_assertion_expired", id, got[id])
		}
	}
	if !reflect.DeepEqual(h.bridge.transfers, []string{"s-1"}) {
		t.Fatalf("transfers attempted for %v, want only s-1", h.bridge.transfers)
	}
}
