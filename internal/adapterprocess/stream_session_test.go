package adapterprocess

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/capturestream"
)

func TestLocalStreamCopyRequiresBoundedEOF(t *testing.T) {
	for _, test := range []struct {
		name, input, output string
		expected, maximum   int64
		wantErr             error
	}{
		{name: "known length", input: "abc", output: "abc", expected: 3, maximum: 4},
		{name: "unknown below maximum", input: "abc", output: "abc", expected: -1, maximum: 4},
		{name: "unknown at maximum", input: "abc", output: "abc", expected: -1, maximum: 3},
		{name: "empty", expected: 0, maximum: 1},
		{name: "short", input: "abc", output: "abc", expected: 4, maximum: 4, wantErr: errLocalStreamLength},
		{name: "expected overflow", input: "abcd", output: "abc", expected: 3, maximum: 4, wantErr: errLocalStreamLength},
		{name: "maximum overflow", input: "abcd", output: "abc", expected: -1, maximum: 3, wantErr: errLocalStreamLength},
	} {
		t.Run(test.name, func(t *testing.T) {
			endpoint := streamEndpoint{expectedBytes: test.expected, reference: capturestream.Reference{MaximumBytes: test.maximum}}
			var received bytes.Buffer
			count, err := copyLocalStream(t.Context(), &received, strings.NewReader(test.input), endpoint)
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("error = %v, want %v", err, test.wantErr)
			}
			requireLocalTestCopy(t, count, received.String(), test.output)
		})
	}
}

func requireLocalTestCopy(t *testing.T, count int64, received, expected string) {
	t.Helper()
	if count != int64(len(expected)) || received != expected {
		t.Fatalf("copied %d bytes %q, want %q", count, received, expected)
	}
}

func TestLocalStreamCopyHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	endpoint := streamEndpoint{expectedBytes: 3, reference: capturestream.Reference{MaximumBytes: 3}}
	var received bytes.Buffer
	count, err := copyLocalStream(ctx, &received, strings.NewReader("abc"), endpoint)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want canceled", err)
	}
	requireLocalTestCopy(t, count, received.String(), "")
}

func TestLocalStreamHandshakeReadsOnlyItsFrame(t *testing.T) {
	server, peer := net.Pipe()
	t.Cleanup(func() { closeLocalStream(server); closeLocalStream(peer) })
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	id := strings.Repeat("a", streamIDLength)
	go func() { _, _ = io.WriteString(peer, id+"\nabc") }()
	if got := readLocalStreamID(server, ctx); got != id {
		t.Fatal("valid stream handshake was rejected")
	}
	var payload [3]byte
	if _, err := io.ReadFull(server, payload[:]); err != nil || string(payload[:]) != "abc" {
		t.Fatalf("remaining payload = %q, %v", payload[:], err)
	}
}

func TestLocalStreamHandshakeRefusesMalformedFrames(t *testing.T) {
	for _, frame := range []string{
		strings.Repeat("A", streamIDLength) + "\n",
		strings.Repeat("a", streamIDLength) + "\r\n",
		strings.Repeat("a", streamIDLength-1) + "\n",
	} {
		server, peer := net.Pipe()
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		go func() {
			_, _ = io.WriteString(peer, frame)
			closeLocalStream(peer)
		}()
		result := readLocalStreamID(server, ctx)
		closeLocalStream(server)
		cancel()
		if result != "" {
			t.Fatal("malformed stream handshake was accepted")
		}
	}
}

func TestLocalStreamRejectsInvalidEndpointSets(t *testing.T) {
	now := time.Now()
	deadline := now.Add(time.Minute)
	reference := capturestream.Reference{
		TransferID: strings.Repeat("a", streamIDLength), Direction: streamFromAdapter,
		MaximumBytes: 5, ExpiresAt: deadline,
	}
	valid := streamEndpoint{reference: reference, expectedBytes: 5, destination: io.Discard}
	empty := streamEndpoint{reference: reference, expectedBytes: 5}
	outOfBounds := streamEndpoint{reference: reference, expectedBytes: 6, destination: io.Discard}
	wrongDirection := streamEndpoint{reference: reference, expectedBytes: 5, source: strings.NewReader("abc")}
	expired := valid
	expired.reference.ExpiresAt = now
	overdue := valid
	overdue.reference.ExpiresAt = deadline.Add(time.Second)
	for _, endpoints := range [][]streamEndpoint{{empty}, {outOfBounds}, {wrongDirection}, {expired}, {overdue}, {valid, valid}} {
		if _, err := indexLocalStreamEndpoints(endpoints, now, deadline); !errors.Is(err, errLocalStreamEndpoint) {
			t.Fatalf("invalid endpoint set = %v, want %v", err, errLocalStreamEndpoint)
		}
	}
}

func TestLocalStreamCallClaimsOnceAcrossConcurrentConnections(t *testing.T) {
	session := &localStreamSession{used: make(map[string]time.Time)}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	endpoint := streamEndpoint{reference: testLocalStreamReference(ctx, "a", streamFromAdapter), destination: io.Discard, expectedBytes: 0}
	call := beginTestLocalStreams(t, session, ctx, endpoint)
	var successful atomic.Int64
	var claims sync.WaitGroup
	for range 16 {
		claims.Go(func() {
			if _, _, ok := call.claim(endpoint.reference.TransferID); ok {
				successful.Add(1)
				call.workers.Done()
			}
		})
	}
	claims.Wait()
	if got := successful.Load(); got != 1 {
		t.Fatalf("successful claims = %d, want exactly one", got)
	}
	if counts, err := call.Finish(false); err != nil || counts != nil {
		t.Fatalf("canceled Finish returned counts %v, error %v", counts, err)
	}
	if _, err := session.Begin(ctx, []streamEndpoint{endpoint}); !errors.Is(err, errLocalStreamEndpoint) {
		t.Fatalf("reused ID error = %v, want invalid endpoint", err)
	}
}

func TestLocalStreamSessionPermissions(t *testing.T) {
	session := newTestLocalStreamSession(t)
	requireLocalStreamMode(t, session.directory, 0o700)
	requireLocalStreamMode(t, session.Endpoint(), 0o600)
	session.Close()
	if _, err := os.Stat(session.directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("closed socket directory error = %v, want not exist", err)
	}
}

func requireLocalStreamMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Fatalf("permissions = %03o, want %03o", got, want)
	}
}

func TestLocalStreamSessionInvalidPathCleanup(t *testing.T) {
	requireLinuxLocalStreams(t)
	root := filepath.Join(t.TempDir(), strings.Repeat("a", 96))
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := newLocalStreamSession(root); !errors.Is(err, errControllerLocalStreamUnavailable) {
		t.Fatalf("too-long endpoint error = %v, want unavailable", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("failed session left directory entries: %d, error %v", len(entries), err)
	}
}

func TestLocalStreamRequiresPrivateRoot(t *testing.T) {
	requireLinuxLocalStreams(t)
	private := t.TempDir()
	other := t.TempDir()
	link := filepath.Join(other, "redirect")
	if err := os.Symlink(private, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(other, 0o750); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{"relative", other, link, filepath.Join(private, "absent")} {
		if _, err := newLocalStreamSession(root); !errors.Is(err, errControllerLocalStreamUnavailable) {
			t.Fatalf("unacceptable socket root error = %v, want unavailable", err)
		}
	}
}

func TestLocalStreamSessionTransfersAndRefusesReplay(t *testing.T) {
	session := newTestLocalStreamSession(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var destination bytes.Buffer
	var aborted atomic.Int64
	abort := func() { aborted.Add(1) }
	download := streamEndpoint{reference: testLocalStreamReference(ctx, "a", streamToAdapter), source: strings.NewReader("to"), expectedBytes: 2, abort: abort}
	upload := streamEndpoint{reference: testLocalStreamReference(ctx, "b", streamFromAdapter), destination: &destination, expectedBytes: -1, abort: abort}
	call := beginTestLocalStreams(t, session, ctx, download, upload)

	sendTestLocalStream(t, session, ctx, upload.reference.TransferID, "from")
	refuseTestLocalStream(t, session, ctx, upload.reference.TransferID)
	refuseTestLocalStream(t, session, ctx, strings.Repeat("c", streamIDLength))
	received := readTestLocalStream(t, session, ctx, download.reference.TransferID)
	counts, err := call.Finish(true)
	if err != nil || !slices.Equal(counts, []int64{2, 4}) {
		t.Fatalf("stream counts = %v, %v", counts, err)
	}
	if received != "to" || destination.String() != "from" {
		t.Fatalf("streams carried %q and %q in wrong direction", received, destination.String())
	}
	if got := aborted.Load(); got != 0 {
		t.Fatalf("successful streams ran %d aborts", got)
	}
	if _, err := session.Begin(ctx, []streamEndpoint{upload}); !errors.Is(err, errLocalStreamEndpoint) {
		t.Fatalf("reissued transfer ID error = %v, want invalid endpoints", err)
	}
}

func TestLocalStreamSessionRejectsReversePayload(t *testing.T) {
	session := newTestLocalStreamSession(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	endpoint := streamEndpoint{reference: testLocalStreamReference(ctx, "a", streamToAdapter), source: strings.NewReader("to"), expectedBytes: 2}
	call := beginTestLocalStreams(t, session, ctx, endpoint)
	peer := dialTestLocalStream(t, session, ctx)
	defer closeLocalStream(peer)
	if _, err := io.WriteString(peer, endpoint.reference.TransferID+"\nreverse data"); err != nil {
		t.Fatal(err)
	}
	if _, err := call.Finish(true); !errors.Is(err, errLocalStreamIncomplete) {
		t.Fatalf("reverse payload error = %v, want incomplete", err)
	}
}

func TestLocalStreamSessionBoundsStalledHandshake(t *testing.T) {
	session := newTestLocalStreamSession(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	endpoint := streamEndpoint{reference: testLocalStreamReference(ctx, "a", streamFromAdapter), destination: io.Discard, expectedBytes: 2}
	call := beginTestLocalStreams(t, session, ctx, endpoint)
	stalled := dialTestLocalStream(t, session, ctx)
	defer closeLocalStream(stalled)
	if _, err := io.WriteString(stalled, "abc"); err != nil {
		t.Fatal(err)
	}
	sendTestLocalStream(t, session, ctx, endpoint.reference.TransferID, "ok")
	requireTestLocalStreamRefusal(t, stalled)
	if _, err := call.Finish(true); err != nil {
		t.Fatal(err)
	}
}

func TestLocalStreamSessionFinishJoinsEndpointWriters(t *testing.T) {
	session := newTestLocalStreamSession(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	sink := &testGatedStreamSink{started: make(chan struct{}), release: make(chan struct{})}
	defer sink.unblock()
	endpoint := streamEndpoint{reference: testLocalStreamReference(ctx, "a", streamFromAdapter), destination: sink, expectedBytes: 1}
	call := beginTestLocalStreams(t, session, ctx, endpoint)
	peer := dialTestLocalStream(t, session, ctx)
	defer closeLocalStream(peer)
	if _, err := io.WriteString(peer, endpoint.reference.TransferID+"\nx"); err != nil {
		t.Fatal(err)
	}
	waitForTestLocalStream(t, ctx, sink.started)
	done := make(chan struct{})
	go func() { _, _ = call.Finish(false); close(done) }()
	waitForTestLocalStream(t, ctx, call.ctx.Done())
	requireLocalFinishBlocked(t, done)
	sink.unblock()
	waitForTestLocalStream(t, ctx, done)
	if sink.closed.Load() || sink.writes.Load() != 1 {
		t.Fatalf("sink closed = %t, writes = %d", sink.closed.Load(), sink.writes.Load())
	}
}

func TestLocalStreamAbortUnblocksInFlightEndpoint(t *testing.T) {
	session := newTestLocalStreamSession(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	sink := &testGatedStreamSink{started: make(chan struct{}), release: make(chan struct{})}
	defer sink.unblock()
	var opened, unopened atomic.Int64
	claimed := streamEndpoint{reference: testLocalStreamReference(ctx, "a", streamFromAdapter), destination: sink, expectedBytes: 1,
		abort: func() { opened.Add(1); sink.unblock() }}
	unclaimed := streamEndpoint{reference: testLocalStreamReference(ctx, "b", streamFromAdapter), destination: io.Discard, expectedBytes: 1,
		abort: func() { unopened.Add(1) }}
	call := beginTestLocalStreams(t, session, ctx, claimed, unclaimed)
	peer := dialTestLocalStream(t, session, ctx)
	if _, err := io.WriteString(peer, claimed.reference.TransferID+"\nx"); err != nil {
		t.Fatal(err)
	}
	waitForTestLocalStream(t, ctx, sink.started)
	done := make(chan struct{})
	go func() { _, _ = call.Finish(false); close(done) }()
	waitForTestLocalStream(t, ctx, done)
	if opened.Load() != 1 || unopened.Load() != 0 || sink.closed.Load() {
		t.Fatalf("abort counts opened=%d unopened=%d, closed=%t", opened.Load(), unopened.Load(), sink.closed.Load())
	}
}

func TestLocalStreamAbortWaitsForTheCallerHook(t *testing.T) {
	socket, peer := net.Pipe()
	t.Cleanup(func() { closeLocalStream(socket); closeLocalStream(peer) })
	wait, stopWaiting := context.WithTimeout(t.Context(), 5*time.Second)
	defer stopWaiting()
	ctx, cancel := context.WithCancel(wait)
	defer cancel()
	hook := &testGatedStreamSink{started: make(chan struct{}), release: make(chan struct{})}
	defer hook.unblock()
	disarm := interruptLocalStream(ctx, socket, func() { _, _ = hook.Write(nil) })
	cancel()
	waitForTestLocalStream(t, wait, hook.started)
	done := make(chan struct{})
	go func() { disarm(); close(done) }()
	requireLocalFinishBlocked(t, done)
	hook.unblock()
	waitForTestLocalStream(t, wait, done)
	if got := hook.writes.Load(); got != 1 {
		t.Fatalf("abort calls = %d, want one", got)
	}
}

func requireLocalFinishBlocked(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
		t.Fatal("Finish returned while a worker still owned the sink")
	default:
	}
}

type testGatedStreamSink struct {
	started, release chan struct{}
	releaseOnce      sync.Once
	writes           atomic.Int64
	closed           atomic.Bool
}

func (s *testGatedStreamSink) Write(p []byte) (int, error) {
	close(s.started)
	<-s.release
	s.writes.Add(1)
	return len(p), nil
}

func (s *testGatedStreamSink) Close() error {
	s.closed.Store(true)
	return nil
}

func (s *testGatedStreamSink) unblock() { s.releaseOnce.Do(func() { close(s.release) }) }

func newTestLocalStreamSession(t *testing.T) *localStreamSession {
	t.Helper()
	requireLinuxLocalStreams(t)
	session, err := newLocalStreamSession(privateStreamTestRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Close)
	return session
}

// privateStreamTestRoot returns a short owner-only root. t.TempDir is
// group- and world-readable, and its long path can exceed the socket endpoint
// limit, so the production root check correctly refuses it.
func privateStreamTestRoot(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "gsc-stream-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(root); err != nil {
			t.Error(err)
		}
	})
	return root
}

func requireLinuxLocalStreams(t *testing.T) {
	t.Helper()
	if !supportsLocalStreamTransport() {
		t.Skip("the process stream binding uses Linux pathname Unix sockets")
	}
}

func testLocalStreamReference(ctx context.Context, hex, direction string) capturestream.Reference {
	deadline, _ := ctx.Deadline()
	return capturestream.Reference{
		TransferID: strings.Repeat(hex, streamIDLength), Direction: direction,
		MaximumBytes: 64, ExpiresAt: deadline,
	}
}

func beginTestLocalStreams(t *testing.T, session *localStreamSession, ctx context.Context, endpoints ...streamEndpoint) *localStreamCall {
	t.Helper()
	call, err := session.Begin(ctx, endpoints)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = call.Finish(false) })
	return call
}

func dialTestLocalStream(t *testing.T, session *localStreamSession, ctx context.Context) *net.UnixConn {
	t.Helper()
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: session.Endpoint(), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeLocalStream(conn) })
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	return conn
}

func sendTestLocalStream(t *testing.T, session *localStreamSession, ctx context.Context, id, data string) {
	t.Helper()
	peer := dialTestLocalStream(t, session, ctx)
	if _, err := io.WriteString(peer, id+"\n"+data); err != nil {
		t.Fatal(err)
	}
	halfCloseTestLocalStream(t, peer)
	if count, err := io.Copy(io.Discard, peer); err != nil || count != 0 {
		t.Fatalf("reverse stream carried %d bytes, error %v", count, err)
	}
}

func readTestLocalStream(t *testing.T, session *localStreamSession, ctx context.Context, id string) string {
	t.Helper()
	peer := dialTestLocalStream(t, session, ctx)
	if _, err := io.WriteString(peer, id+"\n"); err != nil {
		t.Fatal(err)
	}
	halfCloseTestLocalStream(t, peer)
	data, err := io.ReadAll(peer)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func halfCloseTestLocalStream(t *testing.T, peer *net.UnixConn) {
	t.Helper()
	if err := peer.CloseWrite(); err != nil {
		t.Fatal(err)
	}
}

func refuseTestLocalStream(t *testing.T, session *localStreamSession, ctx context.Context, id string) {
	t.Helper()
	peer := dialTestLocalStream(t, session, ctx)
	if _, err := io.WriteString(peer, id+"\n"); err != nil {
		t.Fatal(err)
	}
	requireTestLocalStreamRefusal(t, peer)
}

func requireTestLocalStreamRefusal(t *testing.T, peer *net.UnixConn) {
	t.Helper()
	var data [1]byte
	count, err := peer.Read(data[:])
	var timeout net.Error
	if err == nil || count != 0 || (errors.As(err, &timeout) && timeout.Timeout()) {
		t.Fatalf("connection was not promptly shut down: read %d, error %v", count, err)
	}
}

func waitForTestLocalStream(t *testing.T, ctx context.Context, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
