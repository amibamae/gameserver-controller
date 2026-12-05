package adapterprocess

import (
	"regexp"
	"runtime"
	"strings"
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
