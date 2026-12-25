package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/managementapi"
)

// serverTestTimeout only bounds a failing test; no passing test waits for it.
const serverTestTimeout = 20 * time.Second

// logLines receives controller log output, one Write call per line.
type logLines chan string

func (lines logLines) Write(line []byte) (int, error) {
	lines <- string(line)
	return len(line), nil
}

// next returns the next line with this message, decoded and as written.
func (lines logLines) next(t *testing.T, message string) (map[string]any, string) {
	t.Helper()
	deadline := time.After(serverTestTimeout)
	for {
		select {
		case line := <-lines:
			var event map[string]any
			if json.Unmarshal([]byte(line), &event) == nil && event["message"] == message {
				return event, line
			}
		case <-deadline:
			t.Fatalf("no %q log line", message)
		}
	}
}

// countingListener records the most connections that were open at once.
type countingListener struct {
	net.Listener
	mu        sync.Mutex
	open, max int
}

type countedConn struct {
	net.Conn
	closed func()
}

func (l *countingListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.add(1)
	return &countedConn{Conn: conn, closed: sync.OnceFunc(func() { l.add(-1) })}, nil
}

func (l *countingListener) add(change int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.open += change
	l.max = max(l.max, l.open)
}

func (l *countingListener) mostOpen() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.max
}

func (c *countedConn) Close() error {
	defer c.closed()
	return c.Conn.Close()
}

// testManagementServer is a management server on a loopback TLS listener.
type testManagementServer struct {
	server      *http.Server
	listener    *countingListener
	serveResult chan error
	lines       logLines
	certificate string
	address     string
}

// loopbackTLS returns a TLS configuration for 127.0.0.1 and its certificate file.
func loopbackTLS(t *testing.T) (*tls.Config, string) {
	t.Helper()
	certificate, privateKey := filepath.Join(t.TempDir(), "tls.crt"), filepath.Join(t.TempDir(), "tls.key")
	writeServerCertificate(t, certificate, privateKey)
	tlsConfig, err := managementapi.LoadTLSConfig(certificate, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	return tlsConfig, certificate
}

func startManagementServer(t *testing.T, limit int, handler http.HandlerFunc) *testManagementServer {
	t.Helper()
	tlsConfig, certificate := loopbackTLS(t)
	listener := &countingListener{Listener: loopbackListener(t)}
	address := listener.Addr().String()
	lines := make(logLines, 1024)
	log := controllerLog(lines)
	s := &testManagementServer{server: containedManagementServer(address, handler, log), listener: listener,
		serveResult: make(chan error, 1), lines: lines, certificate: certificate, address: address}
	go func() { s.serveResult <- s.server.Serve(managementTLSListener(listener, tlsConfig, limit, log)) }()
	t.Cleanup(func() {
		if err := s.server.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Errorf("close server: %v", err)
		}
	})
	return s
}

func loopbackListener(t *testing.T) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return listener
}

// client returns a client with its own connections.
func (s *testManagementServer) client(t *testing.T) *http.Client {
	t.Helper()
	client := testHTTPSClient(t, s.certificate)
	client.Timeout = serverTestTimeout
	t.Cleanup(client.CloseIdleConnections)
	return client
}

func (s *testManagementServer) get(client *http.Client, path string) (int, string, error) {
	response, err := client.Get("https://" + s.address + path)
	if err != nil {
		return 0, "", err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	return response.StatusCode, string(body), err
}

func requireStatus(t *testing.T, wanted, status int, err error) {
	t.Helper()
	if err != nil || status != wanted {
		t.Fatalf("response = %d, %v; want %d", status, err, wanted)
	}
}

// failHandshake sends plain HTTP to the TLS listener and waits until the
// server has closed the connection.
func failHandshake(t *testing.T, address string) {
	t.Helper()
	conn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(serverTestTimeout)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	// The read ends with EOF or a reset, whichever the platform reports.
	answer, err := io.ReadAll(conn)
	if !strings.HasPrefix(string(answer), "HTTP/1.0 400 Bad Request") {
		t.Fatalf("plaintext answer = %q, %v", answer, err)
	}
}

// panickingHandler answers /v1/capabilities, panics after starting a response
// to /v1/servers, and panics before responding to anything else.
func panickingHandler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/capabilities":
			w.WriteHeader(http.StatusNoContent)
		case "/v1/servers":
			// More than net/http buffers, so the client sees the response start.
			if _, err := w.Write(bytes.Repeat([]byte("x"), 64<<10)); err != nil {
				t.Errorf("write: %v", err)
			}
			panic("do-not-log-this")
		default:
			panic(errors.New("do-not-log-this"))
		}
	}
}

func requirePanicLine(t *testing.T, lines logLines, path, kind string) {
	t.Helper()
	event, line := lines.next(t, "management request panicked")
	if event["method"] != "GET" || event["path"] != path || event["panic_type"] != kind {
		t.Fatalf("log line = %s, want GET %s and type %s", line, path, kind)
	}
	if strings.Contains(line, "do-not-log-this") {
		t.Fatalf("the log line has the panic value or a path value: %s", line)
	}
}

func TestManagementServerContainsAHandlerPanic(t *testing.T) {
	s := startManagementServer(t, 4, panickingHandler(t))
	client := s.client(t)

	status, body, err := s.get(client, "/v1/operations/do-not-log-this")
	requireStatus(t, http.StatusInternalServerError, status, err)
	if body != `{"type":"about:blank","title":"Internal Server Error","status":500}`+"\n" {
		t.Fatalf("body = %s", body)
	}
	requirePanicLine(t, s.lines, "/v1/operations/{value}", "*errors.errorString")

	status, body, err = s.get(client, "/v1/servers")
	if status != http.StatusOK || err == nil || strings.Contains(body, "about:blank") {
		t.Fatalf("started response = %d, error %v, body %d bytes; want an aborted 200", status, err, len(body))
	}
	requirePanicLine(t, s.lines, "/v1/servers", "string")

	status, _, err = s.get(client, "/v1/capabilities")
	requireStatus(t, http.StatusNoContent, status, err)
	if len(s.lines) != 0 {
		t.Fatalf("unexpected log line %s", <-s.lines)
	}
}

// serveHTTPS serves its handler through serveManagement and nothing else.
func TestServeManagementContainsAHandlerPanic(t *testing.T) {
	tlsConfig, certificate := loopbackTLS(t)
	listener, lines := loopbackListener(t), make(logLines, 1024)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serveManagement(ctx, listener, tlsConfig, panickingHandler(t), controllerLog(lines)) }()

	response := requestUntilResponse(t, testHTTPSClient(t, certificate), listener.Addr().String(), "")
	response.Body.Close()
	if response.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", response.StatusCode)
	}
	requirePanicLine(t, lines, "/v1/operations/{value}", "*errors.errorString")
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("serveManagement = %v, want nil", err)
	}
}

func TestManagementServerReturnsTheSlotOfAFailedHandshake(t *testing.T) {
	s := startManagementServer(t, 1, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	for range 3 {
		failHandshake(t, s.address)
		event, line := s.lines.next(t, "management server error")
		text, _ := event["error"].(string)
		if !strings.HasPrefix(text, "http: TLS handshake error from 127.0.0.1:") || !strings.HasSuffix(text, ": client sent an HTTP request to an HTTPS server") {
			t.Fatalf("log line = %s", line)
		}
	}
	status, _, err := s.get(s.client(t), "/v1/servers")
	requireStatus(t, http.StatusNoContent, status, err)
}

func TestManagementServerBoundsOpenConnections(t *testing.T) {
	const limit, clients = 3, 12
	release := make(chan struct{})
	s := startManagementServer(t, limit, func(w http.ResponseWriter, _ *http.Request) {
		<-release
		w.Header().Set("Connection", "close")
		w.WriteHeader(http.StatusNoContent)
	})
	type result struct {
		status int
		err    error
	}
	results := make(chan result, clients)
	for range clients {
		client := s.client(t)
		go func() {
			status, _, err := s.get(client, "/v1/servers")
			results <- result{status, err}
		}()
	}
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	event, line := s.lines.next(t, "management connection limit reached")
	if event["limit"] != float64(limit) || event["times_reached"] != float64(1) {
		t.Fatalf("log line = %s, want limit %d reached once", line, limit)
	}
	unblock()
	for range clients {
		got := <-results
		requireStatus(t, http.StatusNoContent, got.status, got.err)
	}
	if most := s.listener.mostOpen(); most != limit {
		t.Fatalf("%d connections were open at once, want %d", most, limit)
	}
}

func TestManagementServerShutsDownWhileTheLimitIsReached(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	s := startManagementServer(t, 1, func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		w.WriteHeader(http.StatusNoContent)
	})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	client, answered := s.client(t), make(chan error, 1)
	go func() {
		_, _, err := s.get(client, "/v1/servers")
		answered <- err
	}()
	<-entered
	s.lines.next(t, "management connection limit reached")
	ctx, cancel := context.WithTimeout(context.Background(), serverTestTimeout)
	defer cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- s.server.Shutdown(ctx) }()
	// Serve must return although the only slot is still in use.
	select {
	case err := <-s.serveResult:
		if !errors.Is(err, http.ErrServerClosed) {
			t.Fatalf("Serve = %v, want http.ErrServerClosed", err)
		}
	case <-ctx.Done():
		t.Fatal("Serve did not return while the connection limit was reached")
	}
	unblock()
	if err := <-answered; err != nil {
		t.Fatalf("the request in progress failed: %v", err)
	}
	if err := <-stopped; err != nil {
		t.Fatalf("Shutdown = %v", err)
	}
}

// scriptedListener fails or accepts as told, without a network.
type scriptedListener struct {
	net.Listener
	accept func() (net.Conn, error)
	closes int
}

func (l *scriptedListener) Accept() (net.Conn, error) { return l.accept() }
func (l *scriptedListener) Close() error              { l.closes++; return nil }

func TestLimitedListenerReturnsEachSlotOnce(t *testing.T) {
	failure := errors.New("accept failed")
	server, client := net.Pipe()
	defer client.Close()
	inner := &scriptedListener{accept: func() (net.Conn, error) { return nil, failure }}
	limited := limitConnections(inner, 2, func(string, map[string]any) {})
	for range 3 {
		if _, err := limited.Accept(); err != failure {
			t.Fatalf("Accept = %v, want the listener's error", err)
		}
		if len(limited.slots) != 0 {
			t.Fatalf("%d slots in use after a failed accept, want 0", len(limited.slots))
		}
	}
	inner.accept = func() (net.Conn, error) { return server, nil }
	first, err := limited.Accept()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := limited.Accept(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := first.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if len(limited.slots) != 1 {
		t.Fatalf("%d slots in use after one connection closed twice, want 1", len(limited.slots))
	}
}

type failingCloseConn struct {
	net.Conn
	err error
}

func (c failingCloseConn) Close() error { return c.err }

func TestLimitedListenerReturnsTheSlotWhenCloseFails(t *testing.T) {
	failure := errors.New("close failed")
	inner := &scriptedListener{accept: func() (net.Conn, error) { return failingCloseConn{err: failure}, nil }}
	limited := limitConnections(inner, 1, func(string, map[string]any) {})
	conn, err := limited.Accept()
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != failure {
		t.Fatalf("Close = %v, want the connection's error", err)
	}
	if len(limited.slots) != 0 {
		t.Fatalf("%d slots in use after a failed close, want 0", len(limited.slots))
	}
}

func TestLimitedListenerReportsAFullListenerAtMostOnceAMinute(t *testing.T) {
	var reports []map[string]any
	limited := limitConnections(&scriptedListener{}, 1, func(message string, fields map[string]any) {
		fields["message"] = message
		reports = append(reports, fields)
	})
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := start
	limited.now = func() time.Time { return now }
	limited.slots <- struct{}{}
	if err := limited.Close(); err != nil {
		t.Fatal(err)
	}
	// Closed and full, so each Accept finds the limit reached and returns.
	for _, step := range []struct {
		after   time.Duration
		reports int
		times   int
	}{{0, 1, 1}, {0, 1, 1}, {time.Minute - 1, 1, 1}, {time.Minute, 2, 3}, {2*time.Minute - 1, 2, 3}, {5 * time.Minute, 3, 2}, {6 * time.Minute, 4, 1}} {
		now = start.Add(step.after)
		if _, err := limited.Accept(); !errors.Is(err, net.ErrClosed) {
			t.Fatalf("Accept = %v, want net.ErrClosed", err)
		}
		if len(reports) != step.reports {
			t.Fatalf("after %v: %d reports, want %d", step.after, len(reports), step.reports)
		}
		last := reports[len(reports)-1]
		if last["message"] != "management connection limit reached" || last["limit"] != 1 || last["times_reached"] != step.times {
			t.Fatalf("after %v: report = %v, want limit 1 reached %d times", step.after, last, step.times)
		}
	}
}

// Concurrent Accept calls share the report state; the race detector checks it.
func TestLimitedListenerCountsConcurrentAccepts(t *testing.T) {
	const accepts = 50
	reports := make(chan any, accepts)
	limited := limitConnections(&scriptedListener{}, 1, func(_ string, fields map[string]any) { reports <- fields["times_reached"] })
	limited.slots <- struct{}{}
	if err := limited.Close(); err != nil {
		t.Fatal(err)
	}
	var waiting sync.WaitGroup
	for range accepts {
		waiting.Go(func() {
			if _, err := limited.Accept(); !errors.Is(err, net.ErrClosed) {
				t.Errorf("Accept = %v, want net.ErrClosed", err)
			}
		})
	}
	waiting.Wait()
	if len(reports) != 1 || <-reports != 1 || limited.reached != accepts-1 {
		t.Fatalf("%d more reports and %d unreported, want one report and %d unreported", len(reports), limited.reached, accepts-1)
	}
}

func TestLimitedListenerCloseEndsAWaitingAccept(t *testing.T) {
	server, client := net.Pipe()
	defer client.Close()
	defer server.Close()
	inner := &scriptedListener{accept: func() (net.Conn, error) { return server, nil }}
	full := make(chan struct{})
	limited := limitConnections(inner, 1, func(string, map[string]any) { close(full) })
	if _, err := limited.Accept(); err != nil {
		t.Fatal(err)
	}
	waiting := make(chan error, 1)
	go func() {
		_, err := limited.Accept()
		waiting <- err
	}()
	<-full
	for range 2 {
		if err := limited.Close(); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case err := <-waiting:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("Accept after Close = %v, want net.ErrClosed", err)
		}
	case <-time.After(serverTestTimeout):
		t.Fatal("Accept still waits for a slot after Close")
	}
	if inner.closes != 2 {
		t.Fatalf("the wrapped listener was closed %d times, want 2", inner.closes)
	}
}

func TestServerErrorsAreOneBoundedJSONLine(t *testing.T) {
	for name, test := range map[string]struct{ text, want string }{
		"plain":              {"http: Accept error\n", "http: Accept error"},
		"line breaks":        {"bad\r\n{\"message\":\"forged\"}\x00\n", "bad\r\n{\"message\":\"forged\"}\x00"},
		"invalid UTF-8":      {"bad \xff\xfe name", "bad \uFFFD name"},
		"longest kept whole": {strings.Repeat("x", 1024), strings.Repeat("x", 1024)},
		"truncated":          {strings.Repeat("x", 1025), strings.Repeat("x", 1024) + " (truncated)"},
		"cut inside a rune":  {strings.Repeat("x", 1023) + "\u00e9", strings.Repeat("x", 1023) + "\uFFFD (truncated)"},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			server := containedManagementServer("127.0.0.1:0", http.NotFoundHandler(), controllerLog(&out))
			server.ErrorLog.Print(test.text)
			line := out.String()
			if strings.Count(line, "\n") != 1 || !strings.HasSuffix(line, "\n") || len(line) > 8<<10 {
				t.Fatalf("log output = %q, want one bounded line", line)
			}
			var event map[string]any
			if err := json.Unmarshal([]byte(line), &event); err != nil {
				t.Fatalf("log line is not JSON: %v", err)
			}
			if event["message"] != "management server error" || event["error"] != test.want {
				t.Fatalf("event = %q, want error %q", event, test.want)
			}
		})
	}
}

// TestServeBoundsAndLogsTheListener checks the wiring of the real serve path.
func TestServeBoundsAndLogsTheListener(t *testing.T) {
	value, configPath := servingConfig(t)
	address := value.Controller.ManagementAPI.ListenAddress
	lines := make(logLines, 1024)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serve(ctx, value, configPath, lines) }()
	client := testHTTPSClient(t, value.Controller.ManagementAPI.TLSCertificate)
	requestUntilResponse(t, client, address, "").Body.Close()
	client.CloseIdleConnections()

	failHandshake(t, address)
	lines.next(t, "management server error")

	var held []net.Conn
	defer func() {
		for _, conn := range held {
			conn.Close()
		}
	}()
	for range managementMaxConnections {
		conn, err := net.Dial("tcp", address)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, conn)
	}
	if event, line := lines.next(t, "management connection limit reached"); event["limit"] != float64(64) {
		t.Fatalf("log line = %s, want limit 64", line)
	}
	for _, conn := range held {
		conn.Close()
	}
	requestUntilResponse(t, client, address, "").Body.Close()
	client.CloseIdleConnections()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve = %v, want nil", err)
		}
	case <-time.After(serverTestTimeout):
		t.Fatal("serve did not stop")
	}
}

// The timeouts and the TLS configuration are unchanged: no HTTP/2, TLS 1.2 up.
func TestContainedManagementServerKeepsTimeoutsAndTLSSettings(t *testing.T) {
	s := startManagementServer(t, 2, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	got, want := s.server, newManagementServer(s.address, nil)
	if got.ReadHeaderTimeout != want.ReadHeaderTimeout || got.ReadTimeout != want.ReadTimeout {
		t.Fatalf("read timeouts = %v, %v", got.ReadHeaderTimeout, got.ReadTimeout)
	}
	if got.WriteTimeout != want.WriteTimeout || got.IdleTimeout != want.IdleTimeout || got.MaxHeaderBytes != want.MaxHeaderBytes {
		t.Fatalf("write timeout, idle timeout, header bytes = %v, %v, %d", got.WriteTimeout, got.IdleTimeout, got.MaxHeaderBytes)
	}
	roots := s.client(t).Transport.(*http.Transport).TLSClientConfig.RootCAs
	conn, err := tls.Dial("tcp", s.address, &tls.Config{RootCAs: roots, NextProtos: []string{"h2", "http/1.1"}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if protocol := conn.ConnectionState().NegotiatedProtocol; protocol != "" {
		t.Fatalf("negotiated %q, want no application protocol", protocol)
	}
	if old, err := tls.Dial("tcp", s.address, &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS10, MaxVersion: tls.VersionTLS11}); err == nil {
		old.Close()
		t.Fatal("the listener accepted TLS 1.1")
	}
}
