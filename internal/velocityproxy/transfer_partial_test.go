package velocityproxy

import (
	"testing"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

// Requirement (protocol/conformance/requirements.md, Proxy routing and
// player transfer): a partial transfer remains visible as a partial result
// rather than being reported as full success. Vector:
// velocity-transfer-partial-results.json.
//
// The invocation envelope has only completed, accepted and outcome_unknown
// (rpc adapter-invoke-result schema), so a batch whose sessions all reached a
// final outcome is "completed" even when some failed. The partiality must
// therefore survive in the per-session results and the outcome counts.

func TestMixedTransferBatchStaysVisiblyPartial(t *testing.T) {
	h := newHarness(t)
	h.bridge.backends["paper-main"] = registered(instance, true)
	h.connect("s-move", "velocity-lobby", "cohort-001")
	h.connect("s-fails", "velocity-lobby", "cohort-001")
	h.connect("s-other-cohort", "velocity-lobby", "cohort-002")
	h.bridge.transferErrs["s-fails"] = ErrNotAttempted

	ids := []string{"s-move", "s-fails", "s-gone", "s-other-cohort"}
	response, output := h.mustInvoke("integration.velocity.players.transfer", transferInput(ids...))
	if response.Result.Outcome != adapter.OutcomeCompleted {
		t.Fatalf("envelope outcome = %s, want completed for a batch with no unknown session", response.Result.Outcome)
	}
	want := map[string]string{"s-move": "transferred", "s-fails": "failed", "s-gone": "disconnected", "s-other-cohort": "rejected"}
	got := resultsByID(t, output)
	if len(got) != len(ids) {
		t.Fatalf("got %d results for %d sessions", len(got), len(ids))
	}
	for id, outcome := range want {
		if got[id]["outcome"] != outcome {
			t.Errorf("%s: outcome = %v, want %s", id, got[id]["outcome"], outcome)
		}
	}
	wantCounts := map[string]float64{"transferred": 1, "already_at_destination": 0, "disconnected": 1, "rejected": 1, "failed": 1, "outcome_unknown": 0}
	counts := output["outcome_counts"].(map[string]any)
	for name, value := range wantCounts {
		if counts[name] != value {
			t.Errorf("outcome_counts.%s = %v, want %v", name, counts[name], value)
		}
	}
	if output["requested_count"] != float64(len(ids)) {
		t.Fatalf("requested_count = %v, want %d", output["requested_count"], len(ids))
	}
}

// TestPublishedPartialResultBindsAndAMisreportedOneDoesNot runs the vector's
// request and result through the adapter's own result check. A result that
// reports the failed and unknown sessions as transferred, or drops one, is
// refused.
func TestPublishedPartialResultBindsAndAMisreportedOneDoesNot(t *testing.T) {
	request, result := loadPartialTransferVector(t)
	if err := validateTransferResult(request, result); err != nil {
		t.Fatalf("the published partial result was refused: %v", err)
	}
	misreports := map[string]struct {
		mutate func(*transferResult)
		want   string
	}{
		"counts claim full success": {func(r *transferResult) {
			r.OutcomeCounts = outcomeCounts{Transferred: r.RequestedCount}
		}, "transfer result counts do not match per-session outcomes"},
		"every session marked transferred": {func(r *transferResult) {
			for i := range r.Results {
				r.Results[i].Outcome = "transferred"
			}
		}, "transfer result counts do not match per-session outcomes"},
		"a session dropped": {func(r *transferResult) {
			r.Results = r.Results[1:]
		}, "transfer result does not report every requested session"},
	}
	for name, test := range misreports {
		t.Run(name, func(t *testing.T) {
			_, copied := loadPartialTransferVector(t)
			test.mutate(&copied)
			if err := validateTransferResult(request, copied); err == nil || err.Error() != test.want {
				t.Fatalf("err = %v, want %q", err, test.want)
			}
		})
	}
}

func loadPartialTransferVector(t *testing.T) (transferRequest, transferResult) {
	t.Helper()
	return loadTransferVector(t, "velocity-transfer-partial-results.json")
}

// loadTransferVector returns the transfer request and result of a published
// Velocity transfer vector.
func loadTransferVector(t *testing.T, name string) (transferRequest, transferResult) {
	t.Helper()
	var vector struct {
		Input struct {
			Request transferRequest `json:"transfer_request"`
			Result  transferResult  `json:"transfer_result"`
		} `json:"input"`
	}
	readVector(t, name, &vector)
	if len(vector.Input.Result.Results) == 0 {
		t.Fatal("the vector has no per-session results")
	}
	return vector.Input.Request, vector.Input.Result
}
