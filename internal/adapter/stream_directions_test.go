package adapter

import (
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/capturestream"
)

func TestCapabilityStreamDirectionUsesTheProtocolDirection(t *testing.T) {
	for _, tc := range []struct {
		name        string
		capability  string
		constraints map[string]any
		want        string
	}{
		{"put without a restated direction", "storage.object.put", nil, StreamToAdapter},
		{"get without a restated direction", "storage.object.get", nil, StreamFromAdapter},
		{"capture without a restated direction", "game.backup.capture", nil, StreamFromAdapter},
		{"validate restates its direction", "game.backup.validate", map[string]any{"stream_transfer_direction": StreamToAdapter}, StreamToAdapter},
		{"restore restates its direction", "game.restore", map[string]any{"stream_transfer_direction": StreamToAdapter}, StreamToAdapter},
		{"migrate without a restated direction", "game.migrate", nil, StreamToAdapter},
		{"put contradicts its direction", "storage.object.put", map[string]any{"stream_transfer_direction": StreamFromAdapter}, ""},
		{"direction is not a string", "storage.object.get", map[string]any{"stream_transfer_direction": true}, ""},
		{"non-streamed capability", "game.install", nil, ""},
		{"other capability keeps its declared direction", "hosting.instance.create", map[string]any{"stream_transfer_direction": StreamToAdapter}, StreamToAdapter},
		{"other capability with a non-string direction", "hosting.instance.create", map[string]any{"stream_transfer_direction": 1}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := CapabilityStreamDirection(Capability{Name: tc.capability, Constraints: tc.constraints})
			if got != tc.want {
				t.Fatalf("CapabilityStreamDirection(%s) = %q, want %q", tc.capability, got, tc.want)
			}
		})
	}
}

// TestStreamTransfersUseTheStandardDirectionWithoutARestatedConstraint pins
// the canonical negotiated storage vector: put declares no direction, yet its
// controller_to_adapter transfer is accepted, and a contradiction is refused.
func TestStreamTransfersUseTheStandardDirectionWithoutARestatedConstraint(t *testing.T) {
	now := time.Now()
	transfer := capturestream.Reference{TransferID: "transfer-1", Direction: StreamToAdapter, MaximumBytes: 8, ExpiresAt: now.Add(time.Minute)}
	c := RequestContext{Deadline: now.Add(2 * time.Minute), StreamTransfers: []capturestream.Reference{transfer}}
	profiles := []string{"local-unix-stream-v1"}
	if err := checkStreamTransfers(Capability{Name: "storage.object.put"}, profiles, c, now); err != nil {
		t.Fatalf("standard put transfer refused: %v", err)
	}
	contradicted := Capability{Name: "storage.object.put", Constraints: map[string]any{"stream_transfer_direction": StreamFromAdapter}}
	if err := checkStreamTransfers(contradicted, profiles, c, now); err == nil || err.Error() != "capability does not declare stream transport" {
		t.Fatalf("contradicted direction error = %v", err)
	}
}
