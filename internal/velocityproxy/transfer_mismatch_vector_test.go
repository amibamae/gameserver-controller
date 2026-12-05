package velocityproxy

import "testing"

// Requirement (protocol/conformance/requirements.md, Proxy routing and
// player transfer): a transfer result is used only when it is bound to the
// request's cohort, backends and instance, reports exactly one outcome per
// requested session, and its counts equal the per-session outcomes.
//
// Each published mismatch vector's request and result run through the
// adapter's transfer result check, which every transfer output passes before
// it leaves the adapter. Each vector marks its result invalid, and each must
// be refused with the exact error for the rule it breaks.
//
// No core component checks an untrusted adapter's transfer result yet; that
// part of L113 is not tested here.
func TestPublishedTransferMismatchesAreRefused(t *testing.T) {
	vectors := map[string]string{
		"velocity-transfer-context-mismatch.json":         "transfer result is not bound to the request",
		"velocity-transfer-target-mismatch.json":          "transfer result is not bound to the request",
		"velocity-transfer-count-mismatch.json":           "transfer result counts do not match per-session outcomes",
		"velocity-transfer-duplicate-session-result.json": "transfer result sessions do not match the request",
	}
	for name, want := range vectors {
		t.Run(name, func(t *testing.T) {
			var vector struct {
				Expected struct {
					ResultValidAndBound *bool `json:"result_valid_and_bound"`
				} `json:"expected"`
			}
			readVector(t, name, &vector)
			if vector.Expected.ResultValidAndBound == nil || *vector.Expected.ResultValidAndBound {
				t.Fatalf("the vector does not mark its result invalid")
			}
			request, result := loadTransferVector(t, name)
			if err := validateTransferResult(request, result); err == nil || err.Error() != want {
				t.Fatalf("err = %v, want %q", err, want)
			}
		})
	}
}
