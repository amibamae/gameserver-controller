package adapterprocess

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/capturestream"
)

const (
	childUploadCapability   = "storage.object.put"
	childDownloadCapability = "storage.object.get"
)

type childStreamAdapter struct {
	descriptor adapter.Descriptor
	run        func(adapter.InvokeRequest) (adapter.InvokeResponse, error)
}

func (a childStreamAdapter) Descriptor() adapter.Descriptor { return a.descriptor }

func (a childStreamAdapter) Invoke(_ context.Context, request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	return a.run(request)
}

func childStreamDescriptor(version string) adapter.Descriptor {
	descriptor := fakeDescriptor(version, childUploadCapability, childDownloadCapability)
	descriptor.StreamTransportProfiles = []string{localStreamProfile}
	descriptor.Capabilities[0].Constraints = map[string]any{"stream_transfer_direction": streamToAdapter}
	descriptor.Capabilities[1].Constraints = map[string]any{"stream_transfer_direction": streamFromAdapter}
	descriptor.Capabilities[1].Mutating = false
	return descriptor
}

func childStreamRef(direction string) capturestream.Reference {
	return capturestream.Reference{
		TransferID: strings.Repeat("a", streamIDLength), Direction: direction, MaximumBytes: 8,
		ExpiresAt: time.Now().UTC().Add(time.Minute),
	}
}

func childStreamRequest(version string, ref capturestream.Reference, capability string) adapter.InvokeRequest {
	request := invokeRequest(version, ref.ExpiresAt.Add(time.Minute))
	request.Params.Capability = capability
	request.Params.RequestContext.StreamTransfers = []capturestream.Reference{ref}
	// Storage inputs name the exact object size each transfer must admit.
	request.Params.Input = json.RawMessage(`{"expected_size_bytes":4}`)
	if capability == childUploadCapability {
		request.Params.RequestContext.IdempotencyKey = "upload-fixture-key"
	}
	return request
}

func TestServeLocalStreamOfferSelection(t *testing.T) {
	const endpoint = "/fixture/private/stream.sock"
	for _, test := range []struct {
		name, profile, endpoint string
		enabled, declared       bool
		want                    string
	}{
		{name: "opt in and declared", profile: localStreamProfile, endpoint: endpoint, enabled: true, declared: true, want: localStreamProfile},
		{name: "legacy default", profile: localStreamProfile, endpoint: endpoint, declared: true},
		{name: "descriptor absent", profile: localStreamProfile, endpoint: endpoint, enabled: true},
		{name: "not offered", enabled: true, declared: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			version := loadSchemas(t).ProtocolVersion()
			impl := childStreamAdapter{descriptor: childStreamDescriptor(version)}
			if !test.declared {
				impl.descriptor.StreamTransportProfiles = nil
			}
			responses := serveChildStreamLines(t, impl, test.enabled, childStreamOfferLine(version, test.profile, test.endpoint))
			want := test.want
			if !supportsLocalStreamTransport() {
				want = ""
			}
			checkChildStreamSelection(t, responses[0], want)
		})
	}
}

func childStreamOfferLine(version, profile, endpoint string) string {
	line := initializeLine(version)
	if profile == "" {
		return line
	}
	// The test endpoints contain only wire-allowed ASCII socket path characters.
	return strings.TrimSuffix(line, "}}") + `,"stream_transport":{"profile":"` + profile + `","endpoint":"` + endpoint + `"}}}`
}

func checkChildStreamSelection(t *testing.T, response envelope, want string) {
	t.Helper()
	var result struct {
		Stream string `json:"selected_stream_transport"`
	}
	if response.Error != nil || json.Unmarshal(response.Result, &result) != nil || result.Stream != want {
		t.Fatalf("stream negotiation result %s, error %+v; want %q", response.Result, response.Error, want)
	}
}

func serveChildStreamLines(t *testing.T, impl adapter.Implementation, enabled bool, lines ...string) []envelope {
	t.Helper()
	var output bytes.Buffer
	input := strings.NewReader(strings.Join(lines, "\n") + "\n")
	if err := Serve(context.Background(), impl, input, &output, ServeOptions{Schemas: loadSchemas(t), EnableLocalStreams: enabled}); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(&output)
	responses := make([]envelope, len(lines))
	for i := range responses {
		if err := decoder.Decode(&responses[i]); err != nil {
			t.Fatalf("decode response %d: %v", i, err)
		}
	}
	return responses
}

func TestChildLocalStreamPreflight(t *testing.T) {
	ref := childStreamRef(streamToAdapter)
	request := childStreamRequest("fixture", ref, childUploadCapability)
	s := server{impl: childStreamAdapter{descriptor: childStreamDescriptor("fixture")}, streamEndpoint: "/fixture/stream.sock"}
	for _, test := range []struct {
		name, capability string
		change           func(*capturestream.Reference)
		duplicate        bool
		want             error
	}{
		{name: "valid"},
		{name: "undeclared capability", capability: "unknown", want: errLocalStreamDirection},
		{name: "wrong direction", change: func(ref *capturestream.Reference) { ref.Direction = streamFromAdapter }, want: errLocalStreamReference},
		{name: "upper case ID", change: func(ref *capturestream.Reference) { ref.TransferID = strings.ToUpper(ref.TransferID) }, want: errLocalStreamReference},
		{name: "invalid bound", change: func(ref *capturestream.Reference) { ref.MaximumBytes = 0 }, want: errLocalStreamReference},
		{name: "expired", change: func(ref *capturestream.Reference) { ref.ExpiresAt = time.Now() }, want: errLocalStreamReference},
		{name: "later than invocation", change: func(ref *capturestream.Reference) {
			ref.ExpiresAt = request.Params.RequestContext.Deadline.Add(time.Second)
		}, want: errLocalStreamReference},
		{name: "duplicate is an extra transfer", duplicate: true, want: errLocalStreamBinding},
	} {
		t.Run(test.name, func(t *testing.T) {
			params := request.Params
			if test.capability != "" {
				params.Capability = test.capability
			}
			transfers := []capturestream.Reference{ref}
			if test.change != nil {
				test.change(&transfers[0])
			}
			if test.duplicate {
				transfers = append(transfers, ref)
			}
			params.RequestContext.StreamTransfers = transfers
			streams, err := s.attachLocalStreams(context.Background(), &params)
			if !errors.Is(err, test.want) {
				t.Fatalf("local stream preflight error = %v, want %v", err, test.want)
			}
			if err == nil {
				checkChildStreamClaims(t, streams, params.RequestContext, ref.TransferID)
			}
		})
	}
}

func checkChildStreamClaims(t *testing.T, streams localInvokeStreams, request adapter.RequestContext, id string) {
	t.Helper()
	handle, err := request.OpenStream(id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := request.OpenStream(id); err == nil {
		t.Fatal("a stream was claimed twice")
	}
	if _, err := request.CreateStream(id); err == nil {
		t.Fatal("a read-only transfer was attached as a writable destination")
	}
	if err := handle.Close(); err != nil || streams.finish() {
		t.Fatalf("a closed unread stream completed or returned a close error: %v", err)
	}
}

func TestChildLocalStreamPreservesTypedRefusal(t *testing.T) {
	for _, test := range []struct {
		name, output string
		wantError    bool
	}{
		{name: "successful claim needs a stream", output: `{"upload_state":"uploaded"}`, wantError: true},
		{name: "definitive refusal needs no stream", output: `{"upload_state":"not_uploaded"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			ref := childStreamRef(streamToAdapter)
			request := childStreamRequest("fixture", ref, childUploadCapability)
			s := server{streamEndpoint: "/fixture/no-socket", impl: childStreamAdapter{
				descriptor: childStreamDescriptor("fixture"),
				run: func(request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
					return childStreamReply(request, test.output), nil
				},
			}}
			streams, err := s.attachLocalStreams(context.Background(), &request.Params)
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.invokeWithLocalStreams(context.Background(), request, streams)
			if !test.wantError && (err != nil || string(got.Result.Output) != test.output) {
				t.Fatalf("definitive provider refusal = %s, %v", got.Result.Output, err)
			}
			if test.wantError {
				var invocation *adapter.InvocationError
				if !errors.As(err, &invocation) || !invocation.MayHaveSideEffects || !errors.Is(err, errLocalStreamInterrupted) {
					t.Fatalf("incomplete mutating stream was not classified as uncertain: %v", err)
				}
			}
		})
	}
}

func childStreamReply(request adapter.InvokeRequest, output string) adapter.InvokeResponse {
	return adapter.InvokeResponse{
		JSONRPC: "2.0", ID: request.ID,
		Result: adapter.InvokeResult{Outcome: adapter.OutcomeCompleted, Output: json.RawMessage(output), ObservedAt: time.Now().UTC()},
	}
}

type observedChildReadConn struct {
	net.Conn
	entered chan struct{}
}

func (c observedChildReadConn) Read(buf []byte) (int, error) {
	close(c.entered)
	return c.Conn.Read(buf)
}

func TestChildLocalStreamCancelInterruptsBlockedIO(t *testing.T) {
	conn, peer := net.Pipe()
	defer peer.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered := make(chan struct{})
	handle := &localClientStream{ctx: ctx, cancel: cancel, conn: observedChildReadConn{Conn: conn, entered: entered}}
	handle.stopClose = context.AfterFunc(ctx, func() { _ = conn.Close() })
	done := make(chan error, 1)
	go func() {
		_, err := (localStreamSource{handle}).Read(make([]byte, 1))
		done <- err
	}()
	<-entered
	cancel()
	select {
	case err := <-done:
		if err != errLocalStreamInterrupted || handle.abort() {
			t.Fatalf("canceled reader completed or returned the wrong error: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancel did not release the blocked reader")
	}
}

func TestChildLocalStreamDialErrorIsGeneric(t *testing.T) {
	ref := childStreamRef(streamFromAdapter)
	request := childStreamRequest("fixture", ref, childDownloadCapability)
	s := server{streamEndpoint: filepath.Join(t.TempDir(), "missing.sock"),
		impl: childStreamAdapter{descriptor: childStreamDescriptor("fixture")}}
	streams, err := s.attachLocalStreams(context.Background(), &request.Params)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := request.Params.RequestContext.CreateStream(ref.TransferID)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != errLocalStreamInterrupted || streams.finish() {
		t.Fatalf("failed empty-stream dial completed or returned the wrong error: %v", err)
	}
}

func TestServeLocalUnixStreamPayload(t *testing.T) {
	if !supportsLocalStreamTransport() {
		t.Skip("pathname stream transport is enabled only on Linux")
	}
	for _, test := range []struct {
		name, direction, payload, capability string
		run                                  func(adapter.InvokeRequest, string) (adapter.InvokeResponse, error)
	}{
		{name: "read to EOF", direction: streamToAdapter, payload: "fixture", capability: childUploadCapability, run: childReadLocalStream},
		{name: "write then close", direction: streamFromAdapter, payload: "fixture", capability: childDownloadCapability, run: childWriteLocalStream},
		{name: "close empty destination", direction: streamFromAdapter, capability: childDownloadCapability, run: childWriteLocalStream},
	} {
		t.Run(test.name, func(t *testing.T) {
			listener := listenForChildStream(t)
			defer listener.Close()
			ref := childStreamRef(test.direction)
			received := make(chan error, 1)
			go func() { received <- checkChildWireStream(listener, ref, test.payload) }()
			version := loadSchemas(t).ProtocolVersion()
			request := childStreamRequest(version, ref, test.capability)
			frame, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			impl := childStreamAdapter{descriptor: childStreamDescriptor(version), run: func(request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
				return test.run(request, test.payload)
			}}
			responses := serveChildStreamLines(t, impl, true, childStreamOfferLine(version, localStreamProfile, listener.Addr().String()), string(frame))
			checkChildStreamSelection(t, responses[0], localStreamProfile)
			if err := <-received; err != nil {
				t.Fatal(err)
			}
			if responses[1].Error != nil || len(responses[1].Result) == 0 {
				t.Fatalf("adapter invocation did not succeed: %+v", responses[1].Error)
			}
		})
	}
}

func listenForChildStream(t *testing.T) *net.UnixListener {
	t.Helper()
	directory, err := os.MkdirTemp("", "gsc-str-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(directory); err != nil {
			t.Error(err)
		}
	})
	path := filepath.Join(directory, "stream.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() }) // closes the socket before removing the directory
	if err := listener.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return listener
}

func checkChildWireStream(listener *net.UnixListener, ref capturestream.Reference, payload string) error {
	conn, err := listener.AcceptUnix()
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	handshake := make([]byte, streamIDLength+1)
	if _, err := io.ReadFull(conn, handshake); err != nil || string(handshake) != ref.TransferID+"\n" {
		return errors.New("the socket did not receive the exact transfer handshake")
	}
	if ref.Direction == streamToAdapter {
		return sendChildWireSource(conn, payload)
	}
	data, err := io.ReadAll(conn)
	if err != nil || string(data) != payload {
		return errors.New("the socket did not receive the exact destination bytes and EOF")
	}
	return nil
}

func sendChildWireSource(conn *net.UnixConn, payload string) error {
	if trailing, err := io.ReadAll(conn); err != nil || len(trailing) != 0 {
		return errors.New("the source sent more than its handshake")
	}
	if _, err := io.WriteString(conn, payload); err != nil {
		return err
	}
	return conn.CloseWrite()
}

func childReadLocalStream(request adapter.InvokeRequest, payload string) (adapter.InvokeResponse, error) {
	context := request.Params.RequestContext
	reader, err := context.OpenStream(context.StreamTransfers[0].TransferID)
	if err != nil {
		return adapter.InvokeResponse{}, err
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	if err != nil || string(data) != payload {
		return adapter.InvokeResponse{}, errors.New("adapter did not receive exact source bytes and EOF")
	}
	return childStreamReply(request, `{"upload_state":"uploaded"}`), nil
}

func childWriteLocalStream(request adapter.InvokeRequest, payload string) (adapter.InvokeResponse, error) {
	context := request.Params.RequestContext
	writer, err := context.CreateStream(context.StreamTransfers[0].TransferID)
	if err != nil {
		return adapter.InvokeResponse{}, err
	}
	if payload != "" {
		if _, err := io.WriteString(writer, payload); err != nil {
			return adapter.InvokeResponse{}, err
		}
	}
	if err := writer.Close(); err != nil {
		return adapter.InvokeResponse{}, err
	}
	return childStreamReply(request, `{"transfer_state":"complete"}`), nil
}
