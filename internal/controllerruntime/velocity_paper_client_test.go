package controllerruntime_test

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

// Minimal Java Edition 1.21.4 (769) test client. Unlike protocol 47 in the
// scripted cases, a real server switch goes back through configuration.
// Velocity is in offline mode with client compression disabled.
type paperClient struct {
	net.Conn
	name     string
	messages chan string
	stopped  chan error
}

func joinPaperProxy(t *testing.T, addr, name, host string) *paperClient {
	t.Helper()
	conn, err := net.DialTimeout("tcp4", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c := &paperClient{conn, name, make(chan string, 64), make(chan error, 1)}
	t.Cleanup(func() { conn.Close() })
	if err := mcWrite(conn, 0, mcNumber(769), mcString(host), []byte{99, 221, 2}); err != nil {
		t.Fatal(err)
	}
	if err := mcWrite(conn, 0, mcString(name), make([]byte, 16)); err != nil {
		t.Fatal(err)
	}
	go func() { c.stopped <- c.receive() }()
	return c
}

func (c *paperClient) receive() error {
	r := bufio.NewReader(c)
	id, _, err := mcRead(r)
	if err != nil {
		return err
	}
	if id != 2 {
		return fmt.Errorf("unexpected login packet %x", id)
	}
	if err := mcWrite(c, 3); err != nil {
		return err
	}
	if err := c.configure(r); err != nil {
		return err
	}
	for {
		id, data, err := mcRead(r)
		if err != nil {
			return err
		}
		if err := c.play(r, id, data); err != nil {
			return err
		}
	}
}

func (c *paperClient) configure(r *bufio.Reader) error {
	// Client Information, including particle preference.
	if err := mcWrite(c, 0, mcString("en_us"), []byte{2, 0, 1, 127, 1, 0, 1, 0}); err != nil {
		return err
	}
	for {
		id, data, err := mcRead(r)
		if err != nil {
			return err
		}
		switch id {
		case 2:
			return errors.New("disconnected during configuration")
		case 3:
			return mcWrite(c, 3)
		case 4, 5:
			err = mcWrite(c, id, data)
		case 0x0e:
			err = mcWrite(c, 7, mcNumber(0)) // Request complete registry data.
		}
		if err != nil {
			return err
		}
	}
}

func (c *paperClient) play(r *bufio.Reader, id byte, data []byte) error {
	switch id {
	case 0x1d:
		return errors.New("disconnected from play")
	case 0x27:
		return mcWrite(c, 0x1a, data)
	case 0x37:
		return mcWrite(c, 0x2b, data)
	case 0x42:
		return c.confirmTeleport(data)
	case 0x70:
		if err := mcWrite(c, 0x0e); err != nil {
			return err
		}
		return c.configure(r)
	case 0x1e, 0x73: // Profileless chat (Paper /say) and system chat (Velocity).
		select {
		case c.messages <- string(data):
		default:
			return errors.New("too many chat messages")
		}
	}
	return nil
}

func (c *paperClient) confirmTeleport(data []byte) error {
	_, n := binary.Uvarint(data)
	if n <= 0 || n > 5 {
		return errors.New("invalid teleport ID")
	}
	return mcWrite(c, 0, data[:n])
}

func (c *paperClient) expect(t *testing.T, marker string) {
	t.Helper()
	deadline := time.After(12 * time.Second)
	for {
		select {
		case err := <-c.stopped:
			t.Fatalf("%s awaiting %q: %v", c.name, marker, err)
		case <-deadline:
			t.Fatalf("%s never received %q", c.name, marker)
		case message := <-c.messages:
			if strings.Contains(message, marker) {
				return
			}
			if strings.Contains(message, "Could not verify survival.") {
				t.Fatalf("%s: wake refused", c.name)
			}
		}
	}
}

func TestPaperClientSwitch(t *testing.T) {
	client, server := net.Pipe()
	defer server.Close()
	defer client.Close()
	_ = server.SetDeadline(time.Now().Add(2 * time.Second))
	c := &paperClient{client, "First", make(chan string, 1), make(chan error, 1)}
	go func() { c.stopped <- c.receive() }()
	r := bufio.NewReader(server)
	send := func(id byte, data ...byte) {
		t.Helper()
		if err := mcWrite(server, id, data); err != nil {
			t.Fatal(err)
		}
	}
	want := func(kind byte, payload ...byte) {
		t.Helper()
		id, data, err := mcRead(r)
		if err != nil || id != kind || (payload != nil && !bytes.Equal(payload, data)) {
			t.Fatalf("packet %x %x: %v, want %x %x", id, data, err, kind, payload)
		}
	}
	send(2)
	want(3)
	for i := 0; i < 2; i++ {
		want(0)
		send(0x0e, 0)
		want(7, 0)
		send(3)
		want(3)
		send(0x42, 128, 1, 0)
		want(0, 128, 1)
		send(0x27, 1, 2)
		want(0x1a, 1, 2)
		if i == 0 {
			send(0x70)
			want(0x0e)
		}
	}
	send(0x73, []byte("world marker")...)
	c.expect(t, "world marker")
	// Paper broadcasts console /say through the profileless chat packet.
	send(0x1e, []byte("arrival challenge")...)
	c.expect(t, "arrival challenge")
	send(0x42, 128)
	if err := <-c.stopped; err.Error() != "invalid teleport ID" {
		t.Fatal(err)
	}
}
