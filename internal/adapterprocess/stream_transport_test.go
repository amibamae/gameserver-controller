package adapterprocess

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

func TestLocalStreamEndpointMatchesWireContract(t *testing.T) {
	for _, endpoint := range []string{"/a", "/run/gsc_1/session-2/s.sock", "/" + strings.Repeat("a", 99)} {
		if !validLocalStreamEndpoint(endpoint) {
			t.Errorf("valid socket path refused: %q", endpoint)
		}
	}
	for _, endpoint := range []string{"/", "relative.sock", "/tmp/with space.sock", "/tmp/été.sock", "/tmp/a\x00b", "/" + strings.Repeat("a", 100)} {
		if validLocalStreamEndpoint(endpoint) {
			t.Errorf("invalid socket path accepted: %q", endpoint)
		}
	}
}

func TestLocalTransferIDRequiresExactLowerHex(t *testing.T) {
	if !validLocalTransferID(strings.Repeat("09af", 16)) {
		t.Fatal("valid synthetic transfer ID was refused")
	}
	for _, bad := range []string{"", strings.Repeat("a", 63), strings.Repeat("a", 65), strings.Repeat("A", 64), strings.Repeat("g", 64)} {
		if validLocalTransferID(bad) {
			t.Fatal("invalid synthetic transfer ID was accepted")
		}
	}
}

func TestLocalStreamsDistinguishCompletionFromTypedRefusal(t *testing.T) {
	checks := []struct {
		capability string
		output     string
		complete   bool
	}{
		{"game.backup.capture", `{"outcome":"captured"}`, true},
		{"game.backup.capture", `{"outcome":"rejected"}`, false},
		{"game.backup.capture", `{"outcome":"outcome_unknown"}`, false},
		{"game.restore", `{"outcome":"rejected"}`, false},
		{"game.migrate", `{"outcome":"migrated"}`, true},
		{"storage.object.put", `{"upload_state":"uploaded"}`, true},
		{"storage.object.put", `{"upload_state":"not_uploaded"}`, false},
		{"storage.object.get", `{"transfer_state":"complete"}`, true},
		{"storage.object.get", `{"transfer_state":"partial"}`, false},
		{"game.backup.validate", `{"validation_result":"valid"}`, true},
		{"game.backup.validate", `{"validation_result":"invalid"}`, false},
		{"game.backup.validate", `{"validation_result":"unknown"}`, false},
		{"game.backup.validate", `not JSON`, true},
	}
	for _, check := range checks {
		result := adapter.InvokeResult{Outcome: adapter.OutcomeCompleted, Output: json.RawMessage(check.output)}
		if got := requiresCompletedLocalStreams(check.capability, result); got != check.complete {
			t.Errorf("%s with output %s requires completion = %t, want %t", check.capability, check.output, got, check.complete)
		}
	}
	if requiresCompletedLocalStreams("storage.object.put", adapter.InvokeResult{Outcome: adapter.OutcomeUnknown}) {
		t.Fatal("unknown result was treated as a completed stream")
	}
}
