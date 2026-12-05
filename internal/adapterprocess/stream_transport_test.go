package adapterprocess

import (
	"strings"
	"testing"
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
