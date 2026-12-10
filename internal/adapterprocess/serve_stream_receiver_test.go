package adapterprocess

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/capturestream"
)

// receiverValidateInput is a game.backup.validate input with two manifest
// objects; object_streams lists them in manifest order.
const receiverValidateInput = `{"manifest":{"objects":[` +
	`{"object_ref":{"key":"world"},"size_bytes":4},{"object_ref":{"key":"nether"},"size_bytes":6}]},` +
	`"object_streams":[{"object_ref":{"key":"world"}},{"object_ref":{"key":"nether"}}]}`

func receiverServer(negotiated bool, constraints map[string]any) server {
	descriptor := childStreamDescriptor("fixture")
	descriptor.Capabilities[0].Constraints = constraints
	validate := adapter.Capability{Name: "game.backup.validate", Version: "1", InputSchemaURI: refSchema, OutputSchemaURI: refSchema, RequiredPermissions: []string{}}
	descriptor.Capabilities = append(descriptor.Capabilities, validate, adapter.Capability{Name: "game.install", Version: "1"})
	s := server{impl: childStreamAdapter{descriptor: descriptor}}
	if negotiated {
		s.streamEndpoint = "/fixture/stream.sock"
	}
	return s
}

func receiverRefs(sizes ...int64) []capturestream.Reference {
	refs := make([]capturestream.Reference, len(sizes))
	for index, size := range sizes {
		refs[index] = childStreamRef(streamToAdapter)
		refs[index].TransferID = strings.Repeat(string(rune('a'+index)), streamIDLength)
		refs[index].MaximumBytes = size
	}
	return refs
}

// TestServeRefusesStreamsThatDoNotMatchTheCapability pins the receiver
// checks storage.md requires before an adapter can consume any stream:
// negotiation, the protocol direction, and exactly one transfer per object in
// order, each admitting that object's size.
func TestServeRefusesStreamsThatDoNotMatchTheCapability(t *testing.T) {
	for _, tc := range []struct {
		name, capability, input string
		negotiated              bool
		constraints             map[string]any
		refs                    []capturestream.Reference
		want                    error
	}{
		{name: "put without a restated direction", capability: childUploadCapability, negotiated: true, refs: receiverRefs(4)},
		{name: "validate in manifest order", capability: "game.backup.validate", input: receiverValidateInput, negotiated: true, refs: receiverRefs(4, 6)},
		{name: "streamed capability without negotiation", capability: childUploadCapability, refs: receiverRefs(4), want: errLocalStreamUnavailable},
		{name: "streamed capability with no transfers and no negotiation", capability: childUploadCapability, want: errLocalStreamUnavailable},
		{name: "streamed capability missing its transfer", capability: childUploadCapability, negotiated: true, want: errLocalStreamBinding},
		{name: "validate missing a transfer", capability: "game.backup.validate", input: receiverValidateInput, negotiated: true, refs: receiverRefs(4), want: errLocalStreamBinding},
		{name: "validate with an extra transfer", capability: "game.backup.validate", input: receiverValidateInput, negotiated: true, refs: receiverRefs(4, 6, 6), want: errLocalStreamBinding},
		{name: "validate transfer undersized at its position", capability: "game.backup.validate", input: receiverValidateInput, negotiated: true, refs: receiverRefs(6, 4), want: errLocalStreamReference},
		{name: "validate with reordered objects", capability: "game.backup.validate", negotiated: true, refs: receiverRefs(6, 6),
			input: strings.Replace(receiverValidateInput, `"object_streams":[{"object_ref":{"key":"world"}},{"object_ref":{"key":"nether"}}]`,
				`"object_streams":[{"object_ref":{"key":"nether"}},{"object_ref":{"key":"world"}}]`, 1), want: errLocalStreamBinding},
		{name: "put transfer below the expected size", capability: childUploadCapability, negotiated: true, refs: receiverRefs(3), want: errLocalStreamReference},
		{name: "put declares the opposite direction", capability: childUploadCapability, negotiated: true, refs: receiverRefs(4),
			constraints: map[string]any{"stream_transfer_direction": streamFromAdapter}, want: errLocalStreamDirection},
		{name: "non-streamed capability carries a transfer", capability: "game.install", negotiated: true, refs: receiverRefs(4), want: errLocalStreamDirection},
		{name: "non-streamed capability without transfers", capability: "game.install"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := receiverServer(tc.negotiated, tc.constraints)
			request := childStreamRequest("fixture", childStreamRef(streamToAdapter), tc.capability)
			params := request.Params
			if tc.input != "" {
				params.Input = json.RawMessage(tc.input)
			}
			params.RequestContext.StreamTransfers = tc.refs
			streams, err := s.attachLocalStreams(context.Background(), &params)
			if !errors.Is(err, tc.want) {
				t.Fatalf("receiver error = %v, want %v", err, tc.want)
			}
			if err != nil && len(streams.handles) != 0 {
				t.Fatal("a refused invocation attached streams")
			}
			streams.finish()
		})
	}
}

// TestServeAdvertisesStreamedCapabilitiesOnlyWhenNegotiated pins describe:
// without the selected profile, streamed capabilities and the profile are
// hidden, so they can neither be advertised nor dispatched.
func TestServeAdvertisesStreamedCapabilitiesOnlyWhenNegotiated(t *testing.T) {
	descriptor := receiverServer(true, nil).impl.Descriptor()
	if got := advertisedDescriptor(descriptor, true); len(got.Capabilities) != len(descriptor.Capabilities) || len(got.StreamTransportProfiles) != 1 {
		t.Fatalf("negotiated descriptor = %+v", got)
	}
	hidden := advertisedDescriptor(descriptor, false)
	if len(hidden.Capabilities) != 1 || hidden.Capabilities[0].Name != "game.install" || len(hidden.StreamTransportProfiles) != 0 {
		t.Fatalf("stdio-only descriptor = %+v", hidden)
	}
	if len(descriptor.Capabilities) != 4 {
		t.Fatal("hiding capabilities changed the adapter's own descriptor")
	}
}
