package main

import (
	"errors"
	"net"
	"sync"
	"testing"
	"time"
)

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
