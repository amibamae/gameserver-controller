package adapterprocess

import (
	"context"
	"errors"
	"io"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/capturestream"
)

var (
	errLocalStreamUnavailable = errors.New("stream transfers need the local-unix-stream-v1 profile, which was not negotiated")
	errLocalStreamDirection   = errors.New("capability does not declare a supported stream direction")
	errLocalStreamReference   = errors.New("invalid or duplicate local stream transfer")
	errLocalStreamBinding     = errors.New("stream transfers do not match the capability's exact ordered objects")
	errLocalStreamInterrupted = errors.New("local stream transfer was interrupted")
)

func selectLocalStreamEndpoint(enabled bool, offer *localStreamOffer, descriptor adapter.Descriptor) string {
	if !enabled || !supportsLocalStreamTransport() || offer == nil {
		return ""
	}
	if offer.Profile != localStreamProfile || !validLocalStreamEndpoint(offer.Endpoint) {
		return ""
	}
	if !slices.Contains(descriptor.StreamTransportProfiles, localStreamProfile) {
		return ""
	}
	return offer.Endpoint
}

type localInvokeStreams struct {
	handles  []*localClientStream
	mutating bool
}

// attachLocalStreams checks every transfer against the capability's
// protocol-fixed direction and exact ordered objects before the adapter runs.
// A streamed capability is never dispatched without the negotiated profile,
// even with no transfers; other capabilities must carry no transfers.
func (s *server) attachLocalStreams(ctx context.Context, params *adapter.InvokeParams) (localInvokeStreams, error) {
	request := &params.RequestContext
	if len(request.StreamTransfers) == 0 && adapter.StandardStreamDirection(params.Capability) == "" {
		return localInvokeStreams{}, nil
	}
	if s.streamEndpoint == "" {
		return localInvokeStreams{}, errLocalStreamUnavailable
	}
	capability, direction := localStreamCapability(s.impl.Descriptor(), params.Capability)
	if direction == "" {
		return localInvokeStreams{}, errLocalStreamDirection
	}
	sizes, err := processStreamSizes(*params)
	if err != nil || len(sizes) != len(request.StreamTransfers) {
		return localInvokeStreams{}, errLocalStreamBinding
	}
	if err := validateLocalStreamRefs(capability, direction, sizes, *request); err != nil {
		return localInvokeStreams{}, err
	}
	handles := attachLocalStreamHandles(ctx, s.streamEndpoint, request, direction)
	return localInvokeStreams{handles: handles, mutating: capability.Mutating}, nil
}

// localStreamCapability returns the descriptor row and its standardized
// stream direction, which is "" for an undeclared, non-streamed or
// contradicted capability.
func localStreamCapability(descriptor adapter.Descriptor, name string) (adapter.Capability, string) {
	for _, capability := range descriptor.Capabilities {
		if capability.Name == name {
			return capability, adapter.CapabilityStreamDirection(capability)
		}
	}
	return adapter.Capability{}, ""
}

// validateLocalStreamRefs requires each transfer, in order, to flow in the
// capability's direction and to admit the exact object size at its position.
func validateLocalStreamRefs(capability adapter.Capability, direction string, sizes []int64, request adapter.RequestContext) error {
	now := time.Now()
	deadline := request.Deadline
	if capability.Name == "game.backup.capture" && now.Add(5*time.Minute).Before(deadline) {
		deadline = now.Add(5 * time.Minute)
	}
	seen := make(map[string]bool, len(request.StreamTransfers))
	for index, ref := range request.StreamTransfers {
		if seen[ref.TransferID] || !validLocalStreamRef(ref, direction, now, deadline) || sizes[index] > ref.MaximumBytes {
			return errLocalStreamReference
		}
		seen[ref.TransferID] = true
	}
	return nil
}

func validLocalStreamRef(ref capturestream.Reference, direction string, now, deadline time.Time) bool {
	validTime := ref.ExpiresAt.After(now) && !ref.ExpiresAt.After(deadline)
	return validTime && validLocalTransferID(ref.TransferID) && ref.Direction == direction && ref.MaximumBytes > 0
}

// advertisedDescriptor hides streamed capabilities and the stream profile
// when the session did not negotiate local-unix-stream-v1.
func advertisedDescriptor(descriptor adapter.Descriptor, negotiated bool) adapter.Descriptor {
	if negotiated {
		return descriptor
	}
	capabilities := make([]adapter.Capability, 0, len(descriptor.Capabilities))
	for _, capability := range descriptor.Capabilities {
		if adapter.StandardStreamDirection(capability.Name) == "" {
			capabilities = append(capabilities, capability)
		}
	}
	descriptor.Capabilities = capabilities
	descriptor.StreamTransportProfiles = nil
	return descriptor
}

func attachLocalStreamHandles(ctx context.Context, endpoint string, request *adapter.RequestContext, direction string) []*localClientStream {
	handles := make([]*localClientStream, 0, len(request.StreamTransfers))
	sources := make(map[string]io.ReadCloser)
	destinations := make(map[string]io.WriteCloser)
	for _, ref := range request.StreamTransfers {
		streamContext, cancel := context.WithDeadline(ctx, ref.ExpiresAt)
		handle := &localClientStream{ctx: streamContext, cancel: cancel, endpoint: endpoint, ref: ref}
		handles = append(handles, handle)
		if direction == streamToAdapter {
			sources[ref.TransferID] = localStreamSource{handle}
		} else {
			destinations[ref.TransferID] = localStreamDestination{handle}
		}
	}
	request.SetStreamSources(sources)
	request.SetStreamDestinations(destinations)
	return handles
}

// finish closes every connection, including abandoned handles, without
// initiating any new transfer or marking an unfinished transfer complete.
func (streams localInvokeStreams) finish() bool {
	complete := true
	for _, handle := range streams.handles {
		if !handle.abort() {
			complete = false
		}
	}
	return complete
}

type localClientStream struct {
	ctx      context.Context
	cancel   context.CancelFunc
	endpoint string
	ref      capturestream.Reference

	writeMu   sync.Mutex // orders destination writes before its explicit close
	mu        sync.Mutex
	conn      net.Conn
	stopClose func() bool
	closed    bool
	complete  bool
	failed    bool
}

// connectLocked uses one connection at most. Cancellation also closes the
// socket while another goroutine is blocked reading or writing it.
func (s *localClientStream) connectLocked() (net.Conn, error) {
	if s.closed || s.failed || s.ctx.Err() != nil {
		return nil, errLocalStreamInterrupted
	}
	if s.conn != nil {
		return s.conn, nil
	}
	conn, err := (&net.Dialer{}).DialContext(s.ctx, "unix", s.endpoint)
	if err != nil {
		s.failed = true
		return nil, errLocalStreamInterrupted
	}
	s.stopClose = context.AfterFunc(s.ctx, func() {
		_ = conn.Close() // cancellation only releases the socket
	})
	s.conn = conn
	if err := startLocalStream(conn.(*net.UnixConn), s.ref); err != nil {
		s.failed = true
		_ = s.releaseLocked() // a failed handshake cannot be recovered
		return nil, errLocalStreamInterrupted
	}
	return conn, nil
}

func startLocalStream(conn *net.UnixConn, ref capturestream.Reference) error {
	if err := conn.SetDeadline(ref.ExpiresAt); err != nil {
		return err
	}
	handshake := ref.TransferID + "\n"
	if written, err := io.WriteString(conn, handshake); err != nil || written != len(handshake) {
		return errLocalStreamInterrupted
	}
	if ref.Direction == streamToAdapter {
		return conn.CloseWrite()
	}
	return nil
}

func (s *localClientStream) connection() (net.Conn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.connectLocked()
}

func (s *localClientStream) releaseLocked() error {
	s.closed = true
	if s.conn == nil {
		return nil
	}
	s.stopClose()
	err := s.conn.Close()
	s.conn = nil
	return err
}

func (s *localClientStream) abort() bool {
	s.cancel()
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.releaseLocked() // cleanup cannot certify an unfinished transfer
	return s.complete && !s.failed
}

type localStreamSource struct{ stream *localClientStream }

func (r localStreamSource) Read(buf []byte) (int, error) {
	conn, err := r.stream.connection()
	if err != nil {
		return 0, err
	}
	n, err := conn.Read(buf)
	if err == nil {
		return n, nil
	}
	return n, r.stream.readEnded(err)
}

func (s *localClientStream) readEnded(err error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if errors.Is(err, io.EOF) && !s.closed && s.ctx.Err() == nil {
		s.complete = true
		return io.EOF
	}
	s.failed = true
	return errLocalStreamInterrupted
}

func (r localStreamSource) Close() error {
	r.stream.abort()
	return nil
}

type localStreamDestination struct{ stream *localClientStream }

func (w localStreamDestination) Write(buf []byte) (int, error) {
	w.stream.writeMu.Lock()
	defer w.stream.writeMu.Unlock()
	conn, err := w.stream.connection()
	if err != nil {
		return 0, err
	}
	n, err := conn.Write(buf)
	if err == nil {
		return n, nil
	}
	w.stream.mu.Lock()
	defer w.stream.mu.Unlock()
	w.stream.failed = true
	return n, errLocalStreamInterrupted
}

func (w localStreamDestination) Close() error {
	s := w.stream
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.cancel()
	if s.complete {
		return nil
	}
	// An adapter can explicitly close a claimed destination without a Write,
	// which still needs a connection so the controller can observe empty EOF.
	_, err := s.connectLocked()
	closeErr := s.releaseLocked()
	if err != nil || closeErr != nil || s.ctx.Err() != nil {
		return errLocalStreamInterrupted
	}
	s.complete = true
	return nil
}
