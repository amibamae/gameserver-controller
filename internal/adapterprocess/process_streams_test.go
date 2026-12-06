package adapterprocess

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/capturestream"
)

const (
	streamChildMode = "GSC_LOCAL_STREAM_TEST_CHILD"
	streamTestBody  = "offline backup bytes"
	streamObjectKey = "synthetic/world"
)

type localProcessFixture struct{ mode, version string }

func (f localProcessFixture) Descriptor() adapter.Descriptor {
	return adapter.Descriptor{
		AdapterID: "storage.test", Category: adapter.CategoryStorage, DisplayName: "Scripted storage",
		ImplementationVersion: "1", ProtocolVersions: []string{f.version}, ContractVersions: []string{"1"},
		RequiredPermissions: []string{}, StreamTransportProfiles: []string{localStreamProfile},
		Capabilities: []adapter.Capability{
			f.capability("put", streamToAdapter, true), f.capability("get", streamFromAdapter, false),
		},
	}
}

func (f localProcessFixture) capability(method, direction string, mutating bool) adapter.Capability {
	uri := "urn:gameserver-controller:" + f.version + ":storage:object-" + method
	return adapter.Capability{
		Name: "storage.object." + method, Version: "1", Mutating: mutating,
		InputSchemaURI: uri + "-input", OutputSchemaURI: uri + "-output", RequiredPermissions: []string{},
		Constraints: map[string]any{"stream_transfer_direction": direction},
	}
}

func TestHelperLocalStreamProcess(t *testing.T) {
	mode := os.Getenv(streamChildMode)
	if mode == "" {
		return
	}
	schemas := loadSchemas(t)
	impl := localProcessFixture{mode: mode, version: schemas.ProtocolVersion()}
	if err := Serve(context.Background(), impl, os.Stdin, os.Stdout, ServeOptions{Schemas: schemas, EnableLocalStreams: true}); err != nil {
		os.Exit(2)
	}
	os.Exit(0)
}

func (f localProcessFixture) Invoke(_ context.Context, request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	ctx := request.Params.RequestContext
	id := ctx.StreamTransfers[0].TransferID
	// Deliberately misbehave using a synthetic ID. The process must never
	// surface it in diagnostics.
	fmt.Fprint(os.Stderr, id)
	var output map[string]any
	var err error
	if request.Params.Capability == "storage.object.put" {
		output, err = fixtureReceiveBackup(ctx, id)
	} else {
		output, err = f.sendBackup(ctx, id)
	}
	if err != nil {
		return adapter.InvokeResponse{}, err
	}
	now := time.Now().UTC()
	output["observed_at"] = now
	encoded, err := json.Marshal(output)
	return adapter.InvokeResponse{JSONRPC: "2.0", ID: request.ID,
		Result: adapter.InvokeResult{Outcome: adapter.OutcomeCompleted, Output: encoded, ObservedAt: now}}, err
}

func fixtureReceiveBackup(ctx adapter.RequestContext, id string) (map[string]any, error) {
	reader, err := ctx.OpenStream(id)
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	if err != nil || string(data) != streamTestBody {
		return nil, errors.New("incorrect backup stream")
	}
	return map[string]any{"target": fixtureStreamObject(false), "object_ref": fixtureStreamObject(true),
		"upload_state": "uploaded", "bytes_received": len(data)}, nil
}

func (f localProcessFixture) sendBackup(ctx adapter.RequestContext, id string) (map[string]any, error) {
	writer, err := ctx.CreateStream(id)
	if err != nil {
		return nil, err
	}
	data := streamTestBody
	if f.mode == "short" {
		data = data[:len(data)-1]
	}
	_, writeErr := io.WriteString(writer, data)
	if err := errors.Join(writeErr, writer.Close()); err != nil {
		return nil, err
	}
	return map[string]any{"object_ref": fixtureStreamObject(true), "transfer_state": "complete",
		"bytes_sent": len(streamTestBody), "computed_checksum": fixtureStreamChecksum()}, nil
}

// fixtureStreamChecksum is the SHA-256 of the synthetic body. The put input
// and a completed get output must both carry it.
func fixtureStreamChecksum() map[string]string {
	digest := sha256.Sum256([]byte(streamTestBody))
	return map[string]string{"algorithm": "sha256", "digest": hex.EncodeToString(digest[:])}
}

func fixtureStreamObject(versioned bool) map[string]string {
	ref := map[string]string{
		"adapter_id": "storage.test", "storage_profile_id": "staging-backups", "environment_id": "staging",
		"container": "synthetic", "key": streamObjectKey,
	}
	if versioned {
		ref["version_id"] = "v1"
	}
	return ref
}

func fixtureStreamRequest(t *testing.T, version, method string, reference capturestream.Reference) adapter.InvokeRequest {
	t.Helper()
	input := map[string]any{"expected_size_bytes": len(streamTestBody), "expected_checksum": fixtureStreamChecksum()}
	if method == "put" {
		input["target"] = fixtureStreamObject(false)
	} else {
		input["object_ref"] = fixtureStreamObject(true)
	}
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	return adapter.InvokeRequest{JSONRPC: "2.0", ID: method, Method: "adapter.invoke", Params: adapter.InvokeParams{
		ProtocolVersion: version, Capability: "storage.object." + method, Input: raw,
		RequestContext: adapter.RequestContext{RequestID: method, CorrelationID: "backup-call", OperationID: "backup-1",
			StepID: method, EnvironmentID: "staging", Deadline: reference.ExpiresAt,
			StreamTransfers: []capturestream.Reference{reference}},
	}}
}

type testStreamSink struct{ bytes.Buffer }

func (*testStreamSink) Close() error { return nil }

func TestProcessNegotiatesAndStreamsBothDirections(t *testing.T) {
	process, registry, root := startLocalProcessFixture(t, "exact")
	sourceRequest := fixtureStreamRequest(t, registry.ProtocolVersion(), "put", fixtureStreamReference("a", streamToAdapter))
	id := sourceRequest.Params.RequestContext.StreamTransfers[0].TransferID
	sourceRequest.Params.RequestContext.SetStreamSources(map[string]io.ReadCloser{id: io.NopCloser(strings.NewReader(streamTestBody))})
	if _, err := registry.Invoke(context.Background(), "storage.test", sourceRequest); err != nil {
		t.Fatal(err)
	}
	sinkRequest := fixtureStreamRequest(t, registry.ProtocolVersion(), "get", fixtureStreamReference("b", streamFromAdapter))
	sink := &testStreamSink{}
	id = sinkRequest.Params.RequestContext.StreamTransfers[0].TransferID
	sinkRequest.Params.RequestContext.SetStreamDestinations(map[string]io.WriteCloser{id: sink})
	if _, err := registry.Invoke(context.Background(), "storage.test", sinkRequest); err != nil {
		t.Fatal(err)
	}
	if sink.String() != streamTestBody || process.Diagnostics() != "" {
		t.Fatal("readback bytes or streamed process diagnostic isolation did not match")
	}
	if err := process.Close(); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("socket session was not removed on close: %v", err)
	}
}

func TestProcessRefusesShortReadbackWithSuccessfulClaim(t *testing.T) {
	process, registry, _ := startLocalProcessFixture(t, "short")
	ref := fixtureStreamReference("c", streamFromAdapter)
	request := fixtureStreamRequest(t, registry.ProtocolVersion(), "get", ref)
	sink := &testStreamSink{}
	request.Params.RequestContext.SetStreamDestinations(map[string]io.WriteCloser{ref.TransferID: sink})
	if _, err := registry.Invoke(context.Background(), "storage.test", request); err == nil {
		t.Fatal("a short readback was accepted as completed")
	}
	if sink.Len() >= len(streamTestBody) || process.Diagnostics() != "" {
		t.Fatal("short readback or diagnostic isolation did not match")
	}
}

func startLocalProcessFixture(t *testing.T, mode string) (*Process, *adapter.Registry, string) {
	t.Helper()
	if !supportsLocalStreamTransport() {
		t.Skip("pathname Unix socket transport is enabled only on Linux")
	}
	root := privateStreamTestRoot(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	schemas := loadSchemas(t)
	process, err := Start(context.Background(), schemas, Config{
		Path: executable, Args: []string{"-test.run=^TestHelperLocalStreamProcess$"},
		Env: []string{streamChildMode + "=" + mode}, ControllerID: "test.controller", ControllerVersion: "1",
		StreamSocketRoot: root,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = process.Close() })
	registry, err := adapter.NewRegistry(schemas)
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(process); err != nil {
		t.Fatal(err)
	}
	return process, registry, root
}

func fixtureStreamReference(token, direction string) capturestream.Reference {
	return capturestream.Reference{
		TransferID: strings.Repeat(token, 64), Direction: direction, MaximumBytes: int64(len(streamTestBody)),
		ExpiresAt: time.Now().Add(15 * time.Second).UTC(),
	}
}

func TestProcessStreamLengthsRequireExactOrderedObjectVersions(t *testing.T) {
	manifest := `{"objects":[{"object_ref":{"key":"first","version_id":"v1"},"size_bytes":0},{"object_ref":{"key":"second","version_id":"v2"},"size_bytes":4}]}`
	streams := `"object_streams":[{"object_ref":{"key":"first","version_id":"v1"}},{"object_ref":{"key":"second","version_id":"v2"}}]`
	input := json.RawMessage(`{"manifest":` + manifest + `,` + streams + `}`)
	params := adapter.InvokeParams{Capability: "game.backup.validate", Input: input}
	sizes, err := processStreamSizes(params)
	if err != nil || !slices.Equal(sizes, []int64{0, 4}) {
		t.Fatalf("stream sizes = %v, %v", sizes, err)
	}
	params.Input = bytes.Replace(input, []byte(streams), []byte(strings.Replace(streams, "v2", "v1", 1)), 1)
	if _, err := processStreamSizes(params); err == nil || err.Error() != "stream is not bound to its exact manifest object and size" {
		t.Fatalf("unexpected result for a different stored version: %v", err)
	}
	params = adapter.InvokeParams{Capability: "game.restore",
		Input: json.RawMessage(`{"source_backup":{"operation_data":{"manifest":` + manifest + `}},` + streams + `}`)}
	sizes, err = processStreamSizes(params)
	if err != nil || !slices.Equal(sizes, []int64{0, 4}) {
		t.Fatalf("restore stream sizes = %v, %v", sizes, err)
	}
}

func TestProcessStreamResultsRequireMeasuredCaptureCount(t *testing.T) {
	if !processStreamResultMatches("game.backup.capture", json.RawMessage(`{"size_bytes":0}`), []int64{0}) {
		t.Fatal("measured and reported zero-byte capture was refused")
	}
	for _, raw := range []string{`{"size_bytes":1}`, `{}`, `{"size_bytes":"0"}`} {
		if processStreamResultMatches("game.backup.capture", json.RawMessage(raw), []int64{0}) {
			t.Fatal("unproved capture length was accepted")
		}
	}
}

func TestDeclinedProcessTransportHidesStreamedGameCapabilities(t *testing.T) {
	descriptor := fakeDescriptor(loadSchemas(t).ProtocolVersion(), "game.readiness.check", "game.backup.capture", "game.restore")
	descriptor.StreamTransportProfiles = []string{localStreamProfile}
	withoutStreams, err := processDescriptorForTransport(descriptor, false)
	if err != nil || len(withoutStreams.Capabilities) != 1 {
		t.Fatalf("unexpected stdio-only descriptor: %v", err)
	}
	if withoutStreams.Capabilities[0].Name != "game.readiness.check" || len(withoutStreams.StreamTransportProfiles) != 0 {
		t.Fatal("stdio-only descriptor still offers an unavailable stream")
	}
	selected, err := processDescriptorForTransport(descriptor, true)
	if err != nil || len(selected.Capabilities) != len(descriptor.Capabilities) {
		t.Fatalf("selected transport lost capabilities: %v", err)
	}
	descriptor.StreamTransportProfiles = nil
	if _, err := processDescriptorForTransport(descriptor, true); err == nil {
		t.Fatal("undeclared stream transport was accepted")
	}
	storage := fakeDescriptor(loadSchemas(t).ProtocolVersion(), "storage.object.put")
	const want = "adapter advertises storage.object.put, which needs the local-unix-stream-v1 profile that this transport does not negotiate"
	if _, err := processDescriptorForTransport(storage, false); err == nil || err.Error() != want {
		t.Fatalf("unnegotiated storage descriptor error = %v, want %q", err, want)
	}
}

func TestProcessStreamEndpointsRequireTheAcceptedInvocation(t *testing.T) {
	checks := []struct {
		name   string
		mutate func(*adapter.RequestContext, *capturestream.Reference)
	}{
		{"exact scope", nil},
		{"operation", func(c *adapter.RequestContext, _ *capturestream.Reference) { c.OperationID = "" }},
		{"step", func(c *adapter.RequestContext, _ *capturestream.Reference) { c.StepID = "" }},
		{"environment", func(c *adapter.RequestContext, _ *capturestream.Reference) { c.EnvironmentID = "" }},
		{"direction", func(_ *adapter.RequestContext, ref *capturestream.Reference) { ref.Direction = streamFromAdapter }},
		{"byte limit", func(_ *adapter.RequestContext, ref *capturestream.Reference) { ref.MaximumBytes-- }},
		{"expiry", func(_ *adapter.RequestContext, ref *capturestream.Reference) { ref.ExpiresAt = time.Now() }},
	}
	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			fixture := localProcessFixture{version: loadSchemas(t).ProtocolVersion()}
			ref := fixtureStreamReference("f", streamToAdapter)
			request := fixtureStreamRequest(t, fixture.version, "put", ref)
			c := &request.Params.RequestContext
			c.SetStreamSources(map[string]io.ReadCloser{ref.TransferID: io.NopCloser(strings.NewReader(streamTestBody))})
			if check.mutate != nil {
				check.mutate(c, &c.StreamTransfers[0])
			}
			endpoints, err := processStreamEndpoints(fixture.Descriptor(), request)
			if check.mutate != nil {
				if err == nil || len(endpoints) != 0 {
					t.Fatal("invalid invocation was bound to a stream endpoint")
				}
				return
			}
			if err != nil || len(endpoints) != 1 || endpoints[0].expectedBytes != int64(len(streamTestBody)) {
				t.Fatalf("exact invocation was not bound to the expected size: %v", err)
			}
		})
	}
}

func TestProcessStreamOptInRefusesAnUnsupportedHost(t *testing.T) {
	if supportsLocalStreamTransport() {
		return
	}
	executable := filepath.Join(t.TempDir(), "not-started")
	_, err := Start(context.Background(), loadSchemas(t), Config{
		Path: executable, ControllerID: "test.controller", ControllerVersion: "1", StreamSocketRoot: t.TempDir(),
	})
	if err == nil || err.Error() != "local-unix-stream-v1 requires a Linux adapter host" {
		t.Fatalf("invalid unsupported-platform result: %v", err)
	}
}
