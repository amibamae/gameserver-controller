package adapterprocess

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/amibamae/gameserver-controller/internal/capturestream"
)

const (
	localStreamMaxEndpoints     = 64
	localStreamMaxTombstones    = 4096
	localStreamMaxBytes         = 9007199254740991
	localStreamHandshakeTimeout = time.Second
	localStreamAcceptInterval   = time.Second
)

var (
	errControllerLocalStreamUnavailable = errors.New("local stream session is unavailable")
	errLocalStreamEndpoint              = errors.New("local stream invocation has invalid endpoints")
	errLocalStreamIncomplete            = errors.New("local stream invocation did not complete")
	errLocalStreamLength                = errors.New("local stream length does not match its limit")
	errControllerLocalStreamDirection   = errors.New("local stream sent data in the wrong direction")
)

type streamEndpoint struct {
	reference     capturestream.Reference
	source        io.Reader
	destination   io.Writer
	expectedBytes int64
	abort         func()
}

// localStreamSession owns the socket and only admits transfers registered for
// the current invocation. Used IDs remain refused until their original expiry.
type localStreamSession struct {
	directory string
	listener  *net.UnixListener

	mu     sync.Mutex
	active *localStreamCall
	used   map[string]time.Time
	closed bool

	closeOnce sync.Once
	listening chan struct{}
	workers   sync.WaitGroup
	pending   chan struct{}
}

func newLocalStreamSession(root string) (*localStreamSession, error) {
	root = filepath.Clean(root)
	if !supportsLocalStreamTransport() || !validControllerStreamRoot(root) {
		return nil, errControllerLocalStreamUnavailable
	}
	directory, err := os.MkdirTemp(root, "gsc-s-")
	if err != nil {
		return nil, errControllerLocalStreamUnavailable
	}
	listener, err := listenLocalStream(directory)
	if err != nil {
		removeLocalStreamDirectory(directory)
		return nil, errControllerLocalStreamUnavailable
	}
	session := &localStreamSession{
		directory: directory, listener: listener, used: make(map[string]time.Time),
		listening: make(chan struct{}), pending: make(chan struct{}, localStreamMaxEndpoints),
	}
	go session.accept()
	return session, nil
}

func listenLocalStream(directory string) (*net.UnixListener, error) {
	endpoint := filepath.Join(directory, "stream")
	if !validLocalStreamEndpoint(endpoint) {
		return nil, errControllerLocalStreamUnavailable
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		return nil, errControllerLocalStreamUnavailable
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: endpoint, Net: "unix"})
	if err != nil {
		return nil, errControllerLocalStreamUnavailable
	}
	if err := os.Chmod(endpoint, 0o600); err != nil {
		closeLocalStream(listener)
		return nil, errControllerLocalStreamUnavailable
	}
	return listener, nil
}

func (s *localStreamSession) Endpoint() string { return s.listener.Addr().String() }

// Begin installs one set of endpoints for a deadline-bounded invocation.
func (s *localStreamSession) Begin(ctx context.Context, endpoints []streamEndpoint) (*localStreamCall, error) {
	if ctx == nil {
		return nil, errLocalStreamEndpoint
	}
	deadline, ok := ctx.Deadline()
	if !ok || ctx.Err() != nil {
		return nil, errLocalStreamEndpoint
	}
	now := time.Now()
	index, err := indexLocalStreamEndpoints(endpoints, now, deadline)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.active != nil {
		return nil, errControllerLocalStreamUnavailable
	}
	if err := s.reserveEndpoints(endpoints, now); err != nil {
		return nil, err
	}
	callCtx, cancel := context.WithCancel(ctx)
	call := &localStreamCall{
		session: s, ctx: callCtx, cancel: cancel, index: index,
		endpoints: append([]streamEndpoint(nil), endpoints...),
		results:   make([]int64, len(endpoints)),
		remaining: len(endpoints), complete: make(chan struct{}),
	}
	s.active = call
	return call, nil
}

func indexLocalStreamEndpoints(endpoints []streamEndpoint, now, deadline time.Time) (map[string]int, error) {
	if len(endpoints) == 0 || len(endpoints) > localStreamMaxEndpoints {
		return nil, errLocalStreamEndpoint
	}
	index := make(map[string]int, len(endpoints))
	for i, endpoint := range endpoints {
		if !validLocalStreamEndpointReference(endpoint, now, deadline) {
			return nil, errLocalStreamEndpoint
		}
		id := endpoint.reference.TransferID
		if _, exists := index[id]; exists {
			return nil, errLocalStreamEndpoint
		}
		index[id] = i
	}
	return index, nil
}

func validLocalStreamEndpointReference(endpoint streamEndpoint, now, deadline time.Time) bool {
	ref := endpoint.reference
	authorized := validLocalTransferID(ref.TransferID) && ref.ExpiresAt.After(now) &&
		!ref.ExpiresAt.After(deadline)
	return authorized && endpoint.validTransferBounds() && endpoint.validDirection()
}

func (e streamEndpoint) validTransferBounds() bool {
	maximum := e.reference.MaximumBytes
	return maximum >= 1 && maximum <= localStreamMaxBytes && e.expectedBytes >= -1 && e.expectedBytes <= maximum
}

func (e streamEndpoint) validDirection() bool {
	switch e.reference.Direction {
	case streamToAdapter:
		return e.source != nil && e.destination == nil
	case streamFromAdapter:
		return e.source == nil && e.destination != nil
	default:
		return false
	}
}

// reserveEndpoints is called with the session locked. Record every offered ID
// before the RPC request can disclose it, whether or not an adapter claims it.
func (s *localStreamSession) reserveEndpoints(endpoints []streamEndpoint, now time.Time) error {
	for id, expiry := range s.used {
		if !expiry.After(now) {
			delete(s.used, id)
		}
	}
	if len(s.used)+len(endpoints) > localStreamMaxTombstones {
		return errControllerLocalStreamUnavailable
	}
	for _, endpoint := range endpoints {
		if _, used := s.used[endpoint.reference.TransferID]; used {
			return errLocalStreamEndpoint
		}
	}
	for _, endpoint := range endpoints {
		s.used[endpoint.reference.TransferID] = endpoint.reference.ExpiresAt
	}
	return nil
}

func (s *localStreamSession) Close() {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		call := s.active
		s.mu.Unlock()
		closeLocalStream(s.listener)
		if call != nil {
			_, _ = call.Finish(false) // Partial streams never have completion evidence.
		}
		<-s.listening
		s.workers.Wait()
		removeLocalStreamDirectory(s.directory)
	})
}

func closeLocalStream(stream io.Closer) {
	// Closing is best effort after cancellation or termination. Never include
	// socket details in diagnostics or replace the original failure.
	_ = stream.Close()
}

func removeLocalStreamDirectory(directory string) {
	// Only a session-owned directory which was created exclusively by MkdirTemp
	// reaches here. Remove refuses unexpected entries in that directory.
	_ = os.Remove(directory)
}

func (s *localStreamSession) accept() {
	defer close(s.listening)
	for {
		if err := s.listener.SetDeadline(time.Now().Add(localStreamAcceptInterval)); err != nil {
			go s.Close()
			return
		}
		conn, err := s.listener.AcceptUnix()
		switch {
		case errors.Is(err, os.ErrDeadlineExceeded):
			continue
		case err != nil:
			go s.Close()
			return
		default:
			s.admitConnection(conn)
		}
	}
}

func (s *localStreamSession) admitConnection(conn *net.UnixConn) {
	s.mu.Lock()
	call := s.active
	s.mu.Unlock()
	if call == nil {
		closeLocalStream(conn)
		return
	}
	select {
	case s.pending <- struct{}{}:
		s.workers.Add(1)
		go s.handleConnection(call, conn)
	default:
		closeLocalStream(conn)
	}
}

func (s *localStreamSession) handleConnection(call *localStreamCall, conn *net.UnixConn) {
	defer s.workers.Done()
	defer closeLocalStream(conn)
	stop := context.AfterFunc(call.ctx, func() { closeLocalStream(conn) })
	defer stop()

	id := readLocalStreamID(conn, call.ctx)
	<-s.pending
	if id == "" {
		return
	}
	index, endpoint, ok := call.claim(id)
	if !ok {
		return
	}
	defer call.workers.Done()
	call.runEndpoint(conn, index, endpoint)
}

func readLocalStreamID(conn net.Conn, ctx context.Context) string {
	deadline, _ := ctx.Deadline()
	deadline = earlierLocalStreamDeadline(deadline, time.Now().Add(localStreamHandshakeTimeout))
	if err := conn.SetReadDeadline(deadline); err != nil {
		return ""
	}
	var frame [streamIDLength + 1]byte
	if _, err := io.ReadFull(conn, frame[:]); err != nil || frame[streamIDLength] != '\n' {
		return ""
	}
	id := string(frame[:streamIDLength])
	if !validLocalTransferID(id) {
		return ""
	}
	return id
}

func earlierLocalStreamDeadline(left, right time.Time) time.Time {
	if left.Before(right) {
		return left
	}
	return right
}

type localStreamCall struct {
	session   *localStreamSession
	ctx       context.Context
	cancel    context.CancelFunc
	index     map[string]int
	endpoints []streamEndpoint

	mu        sync.Mutex
	results   []int64
	remaining int
	stopping  bool
	complete  chan struct{}
	workers   sync.WaitGroup

	finishOnce sync.Once
	counts     []int64
}

func (c *localStreamCall) claim(id string) (int, streamEndpoint, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	i, ok := c.index[id]
	if !ok || c.stopping || c.ctx.Err() != nil {
		return 0, streamEndpoint{}, false
	}
	endpoint := c.endpoints[i]
	if !endpoint.reference.ExpiresAt.After(time.Now()) {
		return 0, streamEndpoint{}, false
	}
	delete(c.index, id)
	c.workers.Add(1)
	return i, endpoint, true
}

func (c *localStreamCall) runEndpoint(conn *net.UnixConn, index int, endpoint streamEndpoint) {
	ctx, cancel := context.WithDeadline(c.ctx, endpoint.reference.ExpiresAt)
	defer cancel()
	if err := conn.SetDeadline(endpoint.reference.ExpiresAt); err != nil {
		c.cancel()
		return
	}
	disarm := interruptLocalStream(ctx, conn, endpoint.abort)
	count, err := transferLocalStream(ctx, conn, endpoint)
	disarm()
	if err != nil || ctx.Err() != nil {
		c.cancel()
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.results[index] = count
	c.remaining--
	if c.remaining == 0 {
		close(c.complete)
	}
}

// interruptLocalStream closes the socket and asks the caller's abort hook to
// unblock its own I/O on expiration or cancellation. Disarming also joins a
// hook that has started so it cannot touch caller resources after Finish.
func interruptLocalStream(ctx context.Context, conn io.Closer, abort func()) (disarm func()) {
	interrupted := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(interrupted)
		closeLocalStream(conn)
		if abort != nil {
			abort()
		}
	})
	return func() {
		if !stop() {
			<-interrupted
		}
	}
}

// Finish waits for transport completion after a successful RPC. A failed RPC
// cancels immediately. Endpoint workers always finish before the caller can
// close or reuse its readers and writers. A supplied abort hook must unblock
// its endpoint I/O on cancellation.
func (c *localStreamCall) Finish(requireComplete bool) ([]int64, error) {
	if !requireComplete {
		c.cancel()
	}
	c.finishOnce.Do(func() {
		if requireComplete && c.awaitCompletion() {
			c.counts = append([]int64(nil), c.results...)
		}
		c.stopAndJoin()
	})
	if !requireComplete {
		return nil, nil
	}
	if c.counts == nil {
		return nil, errLocalStreamIncomplete
	}
	return append([]int64(nil), c.counts...), nil
}

func (c *localStreamCall) awaitCompletion() bool {
	select {
	case <-c.complete:
		return c.ctx.Err() == nil
	case <-c.ctx.Done():
		return false
	}
}

func (c *localStreamCall) stopAndJoin() {
	c.mu.Lock()
	c.stopping = true
	c.cancel()
	c.mu.Unlock()
	c.workers.Wait()
	c.session.mu.Lock()
	c.session.active = nil
	c.session.mu.Unlock()
}

func transferLocalStream(ctx context.Context, conn *net.UnixConn, endpoint streamEndpoint) (int64, error) {
	if endpoint.reference.Direction == streamFromAdapter {
		return copyLocalStream(ctx, endpoint.destination, conn, endpoint)
	}
	return sendLocalStream(ctx, conn, endpoint)
}

func sendLocalStream(ctx context.Context, conn *net.UnixConn, endpoint streamEndpoint) (int64, error) {
	peerDone := make(chan error, 1)
	go func() {
		err := requireLocalStreamEOF(conn)
		if err != nil {
			closeLocalStream(conn)
		}
		peerDone <- err
	}()
	count, err := copyLocalStream(ctx, conn, endpoint.source, endpoint)
	if err != nil {
		closeLocalStream(conn)
		<-peerDone
		return count, err
	}
	writeErr := conn.CloseWrite()
	if writeErr != nil {
		closeLocalStream(conn)
	}
	peerErr := <-peerDone
	if writeErr != nil {
		return count, writeErr
	}
	if peerErr != nil {
		return count, errControllerLocalStreamDirection
	}
	return count, nil
}

type localStreamReader struct {
	ctx    context.Context
	source io.Reader
}

func (r localStreamReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.source.Read(p)
}

type localStreamWriter struct {
	ctx         context.Context
	destination io.Writer
}

func (w localStreamWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	return w.destination.Write(p)
}

func copyLocalStream(ctx context.Context, destination io.Writer, source io.Reader, endpoint streamEndpoint) (int64, error) {
	limit := endpoint.reference.MaximumBytes
	if endpoint.expectedBytes >= 0 {
		limit = endpoint.expectedBytes
	}
	reader := localStreamReader{ctx, source}
	writer := localStreamWriter{ctx, destination}
	count, err := io.Copy(writer, &io.LimitedReader{R: reader, N: limit})
	if err != nil {
		return count, err
	}
	if endpoint.expectedBytes >= 0 && count != endpoint.expectedBytes {
		return count, errLocalStreamLength
	}
	if count == limit {
		if err := requireLocalStreamEOF(reader); err != nil {
			return count, errLocalStreamLength
		}
	}
	return count, ctx.Err()
}

// requireLocalStreamEOF reads at most one extra byte, so overflow or reverse
// traffic is refused before any such byte reaches an owned endpoint.
func requireLocalStreamEOF(reader io.Reader) error {
	var extra [1]byte
	_, err := io.ReadFull(reader, extra[:])
	if err == io.EOF {
		return nil
	}
	if err == nil {
		return errLocalStreamLength
	}
	return err
}
