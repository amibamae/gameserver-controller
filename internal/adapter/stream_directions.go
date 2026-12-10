package adapter

// Stream directions fixed by the protocol for each streamed capability.
const (
	StreamToAdapter   = "controller_to_adapter"
	StreamFromAdapter = "adapter_to_controller"
)

// StandardStreamDirection returns the direction the protocol fixes for a
// streamed capability (storage.md and games.md), or "" when the capability
// does not stream.
func StandardStreamDirection(capability string) string {
	switch capability {
	case "storage.object.get", "game.backup.capture":
		return StreamFromAdapter
	case "storage.object.put", "game.backup.validate", "game.restore", "game.migrate":
		return StreamToAdapter
	default:
		return ""
	}
}

// CapabilityStreamDirection returns a descriptor capability's stream
// direction. For a capability the protocol streams, that is the standardized
// direction: the optional stream_transfer_direction constraint may restate it,
// and a contradiction yields "" so callers refuse it. Any other capability
// streams only in the direction its constraint declares, as before; the
// protocol defines no transfers for it, so "" means it does not stream.
func CapabilityStreamDirection(capability Capability) string {
	standard := StandardStreamDirection(capability.Name)
	declared, present := capability.Constraints["stream_transfer_direction"]
	text, _ := declared.(string)
	if standard == "" || !present || text == standard {
		return standardOrDeclared(standard, text)
	}
	return ""
}

func standardOrDeclared(standard, declared string) string {
	if standard != "" {
		return standard
	}
	return declared
}
