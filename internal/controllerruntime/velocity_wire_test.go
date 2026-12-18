package controllerruntime_test

// Minimal offline Java Edition protocol 47 peers. Velocity performs real login,
// command dispatch, status ping and server switching. No game server is started.
import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

func mcNumber(n int) []byte {
	return binary.AppendUvarint(nil, uint64(n))
}

func mcString(s string) []byte {
	return append(mcNumber(len(s)), s...)
}

func mcWrite(c net.Conn, kind byte, parts ...[]byte) error {
	frame := []byte{kind}
	for _, part := range parts {
		frame = append(frame, part...)
	}
	_, err := c.Write(append(mcNumber(len(frame)), frame...))
	return err
}

func mcRead(r *bufio.Reader) (byte, []byte, error) {
	n, err := binary.ReadUvarint(r)
	if err != nil {
		return 0, nil, err
	}
	if n == 0 || n > 1<<20 {
		return 0, nil, errors.New("invalid Minecraft frame size")
	}
	b := make([]byte, int(n))
	_, err = io.ReadFull(r, b)
	return b[0], b[1:], err
}

type lobbyPlayer struct {
	net.Conn
	in *bufio.Reader
}

func joinProxy(t *testing.T, address, name, host string) *lobbyPlayer {
	t.Helper()
	c, err := net.DialTimeout("tcp4", address, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	p := &lobbyPlayer{c, bufio.NewReader(c)}
	if err = mcWrite(c, 0, []byte{47}, mcString(host), []byte{99, 221, 2}); err != nil {
		t.Fatal(err)
	}
	if err = mcWrite(c, 0, mcString(name)); err != nil {
		t.Fatal(err)
	}
	p.expect(t, "gsc-connected-lobby")
	return p
}

func (p *lobbyPlayer) command(t *testing.T, cmd string) {
	t.Helper()
	if err := mcWrite(p, 1, mcString(cmd)); err != nil {
		t.Fatal(err)
	}
}

func (p *lobbyPlayer) expect(t *testing.T, marker string) {
	t.Helper()
	p.SetReadDeadline(time.Now().Add(15 * time.Second))
	for {
		id, data, err := mcRead(p.in)
		if err != nil {
			t.Fatalf("waiting for %s: %v", marker, err)
		}
		if id == 2 && bytes.Contains(data, []byte(marker)) {
			return
		}
		if marker == "Could not verify survival." && id == 2 && bytes.Contains(data, []byte("Connecting to survival.")) {
			t.Fatal("transfer authorized without valid restore and readiness evidence")
		}
		if id == 2 && bytes.Contains(data, []byte("Could not verify survival.")) {
			t.Fatalf("unexpected refusal waiting for %s", marker)
		}
		if id == 0 {
			_ = mcWrite(p, 0, data)
		}
	}
}

func localSocket(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

type wireBackend struct {
	addr, label string
	mu          sync.Mutex
	events      []string
	refusePing  bool
	beforePong  func()
}

func newWireBackend(t *testing.T, label string, refuse bool) *wireBackend {
	l := localSocket(t)
	b := &wireBackend{label: label, addr: l.Addr().String(), refusePing: refuse}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go b.serve(c)
		}
	}()
	return b
}

func (b *wireBackend) record(event string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.events = append(b.events, event)
}

func (b *wireBackend) history() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Join(b.events, ",")
}

func (b *wireBackend) serve(c net.Conn) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(45 * time.Second))
	r := bufio.NewReader(c)
	id, hello, err := mcRead(r)
	if err != nil || id != 0 || len(hello) == 0 {
		return
	}
	id, data, err := mcRead(r)
	if err != nil || id != 0 {
		return
	}
	if hello[len(hello)-1] == 1 {
		b.ping(c, r)
		return
	}
	b.login(c, r, data)
}

func (b *wireBackend) onPing(f func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.beforePong = f
}

func (b *wireBackend) ping(c net.Conn, r *bufio.Reader) {
	b.record("ping")
	b.mu.Lock()
	hook := b.beforePong
	b.mu.Unlock()
	if hook != nil {
		hook()
	}
	if b.refusePing {
		return
	}
	const status = `{"version":{"name":"1.8","protocol":47},"players":{"max":8,"online":0},"description":{"text":"offline"}}`
	if mcWrite(c, 0, mcString(status)) != nil {
		return
	}
	if id, data, err := mcRead(r); err == nil && id == 1 {
		_ = mcWrite(c, 1, data)
	}
}

func (b *wireBackend) login(c net.Conn, r *bufio.Reader, data []byte) {
	if len(data) < 2 || int(data[0]) != len(data)-1 {
		return
	}
	name := string(data[1:])
	b.record(name)
	if mcWrite(c, 2, mcString("00000000-0000-4000-8000-000000000001"), mcString(name)) != nil {
		return
	}
	// Join Game with a fixed entity ID and a default overworld.
	if mcWrite(c, 1, []byte{0, 0, 0, 1, 0, 0, 1, 8}, mcString("default"), []byte{0}) != nil {
		return
	}
	// Only the destination peer can confirm arrival. The bridge sends no test markers.
	_ = mcWrite(c, 2, mcString(`{"text":"gsc-connected-`+b.label+`"}`), []byte{0})
	_, _ = io.Copy(io.Discard, r)
	b.record("left-" + name)
}

func (b *wireBackend) awaitLeave(t *testing.T, name string) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		if strings.Contains(b.history(), "left-"+name) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("previous connection still active")
}
