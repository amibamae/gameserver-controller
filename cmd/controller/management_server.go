package main

import (
	"crypto/tls"
	stdlog "log"
	"net"
	"net/http"
	"strings"
	"sync"

	"github.com/amibamae/gameserver-controller/internal/managementapi"
)

// managementMaxConnections bounds how many management connections are open at
// once, including those still in the TLS handshake. It is far above what a few
// operators and automation clients use, and it caps what unauthenticated
// clients can cost: at most this many goroutines, sockets and request headers
// of up to MaxHeaderBytes each.
//
// The bound protects the controller, not access to the API. The listener
// cannot tell an operator from anyone else before a request arrives, so one
// client that can reach the port can hold every slot and keep the operator
// out: a connection that never sends a request lasts about 10 seconds, and any
// answered request, including a 401, earns another 120 seconds of idle time.
// Operations, monitoring and the private wake route keep running meanwhile.
// Later connections wait in the kernel's backlog and are served as slots free
// up. The log reports a full listener; the remedy is to restrict who can reach
// the port.
const managementMaxConnections = 64

// maxServerErrorBytes bounds the server error text in one log line, before
// JSON escaping.
const maxServerErrorBytes = 1024

// containedManagementServer is newManagementServer with handler panics
// contained and the server's own errors sent to the controller log.
func containedManagementServer(address string, handler http.Handler, log func(string, map[string]any)) *http.Server {
	server := newManagementServer(address, managementapi.ContainPanics(handler, log))
	server.ErrorLog = stdlog.New(serverErrorWriter(log), "", 0)
	return server
}

// managementTLSListener serves TLS on at most limit connections of listener.
func managementTLSListener(listener net.Listener, tlsConfig *tls.Config, limit int, log func(string, map[string]any)) net.Listener {
	return tls.NewListener(limitConnections(listener, limit, log), tlsConfig)
}

// serverErrorWriter logs each http.Server error as one controller log line.
// The standard logger makes one Write call per error.
type serverErrorWriter func(string, map[string]any)

func (log serverErrorWriter) Write(text []byte) (int, error) {
	log("management server error", map[string]any{"error": boundedServerError(string(text))})
	return len(text), nil
}

// boundedServerError limits text that a client can influence. The controller
// log's JSON encoding escapes line breaks and other control characters.
func boundedServerError(text string) string {
	text = strings.TrimSpace(text)
	if len(text) > maxServerErrorBytes {
		text = text[:maxServerErrorBytes] + " (truncated)"
	}
	return strings.ToValidUTF8(text, "\uFFFD")
}

// limitedListener accepts a connection only while it has a free slot. A
// connection holds its slot until it is closed.
type limitedListener struct {
	net.Listener
	slots     chan struct{}
	closed    chan struct{}
	closeOnce sync.Once
	log       func(string, map[string]any)
}

func limitConnections(listener net.Listener, limit int, log func(string, map[string]any)) *limitedListener {
	return &limitedListener{Listener: listener, slots: make(chan struct{}, limit), closed: make(chan struct{}), log: log}
}

func (l *limitedListener) Accept() (net.Conn, error) {
	if !l.acquire() {
		return nil, net.ErrClosed
	}
	conn, err := l.Listener.Accept()
	if err != nil {
		l.release()
		return nil, err
	}
	return &limitedConn{Conn: conn, release: sync.OnceFunc(l.release)}, nil
}

// acquire takes a slot, waiting for one if necessary. It reports false if the
// listener closed first.
func (l *limitedListener) acquire() bool {
	select {
	case l.slots <- struct{}{}:
		return true
	default:
	}
	l.log("management connection limit reached", map[string]any{"limit": cap(l.slots)})
	select {
	case l.slots <- struct{}{}:
		return true
	case <-l.closed:
		return false
	}
}

func (l *limitedListener) release() { <-l.slots }

// Close also ends an Accept that is waiting for a slot. http.Server.Shutdown
// waits for that Accept to end, whatever its own deadline.
func (l *limitedListener) Close() error {
	l.closeOnce.Do(func() { close(l.closed) })
	return l.Listener.Close()
}

// limitedConn returns its slot on the first Close; TLS and HTTP can both
// close a connection.
type limitedConn struct {
	net.Conn
	release func()
}

func (c *limitedConn) Close() error {
	defer c.release()
	return c.Conn.Close()
}
