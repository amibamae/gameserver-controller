package adapterprocess

import (
	"encoding/json"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

const (
	localStreamProfile = "local-unix-stream-v1"
	streamToAdapter    = "controller_to_adapter"
	streamFromAdapter  = "adapter_to_controller"
	streamIDLength     = 64
)

type localStreamOffer struct {
	Profile  string `json:"profile"`
	Endpoint string `json:"endpoint"`
}

var localStreamEndpointPattern = regexp.MustCompile(`^/[A-Za-z0-9_./-]{1,99}$`)

func validLocalStreamEndpoint(endpoint string) bool {
	return localStreamEndpointPattern.MatchString(endpoint)
}

// Enable the process transport only on the reference OS, which provides
// pathname Unix sockets and private directory permissions.
func supportsLocalStreamTransport() bool { return runtime.GOOS == "linux" }

func validLocalTransferID(id string) bool {
	return len(id) == streamIDLength && strings.IndexFunc(id, outsideLowerHex) == -1
}

func outsideLowerHex(character rune) bool {
	return (character < '0' || character > '9') && (character < 'a' || character > 'f')
}

// Only successful claims require a completed byte stream. A typed refusal
// can report a definitive outcome without consuming a transfer.
func requiresCompletedLocalStreams(capability string, result adapter.InvokeResult) bool {
	if result.Outcome != adapter.OutcomeCompleted {
		return false
	}
	var outcome struct {
		Game       string `json:"outcome"`
		Upload     string `json:"upload_state"`
		Readback   string `json:"transfer_state"`
		Validation string `json:"validation_result"`
	}
	if json.Unmarshal(result.Output, &outcome) != nil {
		return true
	}
	switch capability {
	case "game.backup.capture", "game.restore", "game.migrate":
		return !slices.Contains([]string{"rejected", "outcome_unknown"}, outcome.Game)
	case "storage.object.put":
		return !slices.Contains([]string{"not_uploaded", "unknown"}, outcome.Upload)
	case "storage.object.get":
		return !slices.Contains([]string{"partial", "unknown"}, outcome.Readback)
	case "game.backup.validate":
		return !slices.Contains([]string{"invalid", "unknown"}, outcome.Validation)
	default:
		return true
	}
}
