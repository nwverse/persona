// Package agyacpgate implements the fake ACP worker's readiness handshake.
//
//persona:layer testkit
package agyacpgate

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"testing"
	"time"
)

// Gate matches a fixture token and event so unrelated connections cannot signal readiness.
type Gate struct {
	listener *net.TCPListener
	token    string
}

// New opens a loopback listener scoped to t.
func New(t testing.TB) *Gate {
	t.Helper()
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return &Gate{listener: ln, token: rand.Text()}
}

// Env gives the fake worker the address and token for this gate.
func (g *Gate) Env() map[string]string {
	return map[string]string{
		"FAKE_ACP_GATE_ADDR":  g.listener.Addr().String(),
		"FAKE_ACP_GATE_TOKEN": g.token,
	}
}

// Wait accepts connections until the expected event arrives. The caller closes the returned connection.
func (g *Gate) Wait(t testing.TB, event string) *net.TCPConn {
	t.Helper()
	conn, err := g.waitEvent(event)
	if err != nil {
		t.Fatalf("waiting for fake ACP gate %q: %v", event, err)
	}
	return conn
}

// Result preserves both the concrete gate connection and the wait error.
type Result struct {
	Conn *net.TCPConn
	Err  error
}

// WaitAsync lets the test observe another result while waiting for the gate.
// The receiver owns Conn; if ctx is canceled before delivery, WaitAsync closes it.
// Call Close when abandoning the wait to interrupt the listener.
func (g *Gate) WaitAsync(ctx context.Context, event string) <-chan Result {
	result := make(chan Result)
	go func() {
		conn, err := g.waitEvent(event)
		select {
		case result <- Result{Conn: conn, Err: err}:
		case <-ctx.Done():
			if conn != nil {
				_ = conn.Close()
			}
		}
	}()
	return result
}

func (g *Gate) waitEvent(event string) (*net.TCPConn, error) {
	deadline := time.Now().Add(30 * time.Second)
	if err := g.listener.SetDeadline(deadline); err != nil {
		return nil, err
	}
	want := g.token + " " + event + "\n"
	got := make([]byte, len(want))
	for {
		conn, err := g.listener.AcceptTCP()
		if err != nil {
			return nil, err
		}
		readDeadline := time.Now().Add(time.Second)
		if deadline.Before(readDeadline) {
			readDeadline = deadline
		}
		_ = conn.SetReadDeadline(readDeadline)
		if _, err := io.ReadFull(conn, got); err == nil && string(got) == want {
			return conn, nil
		}
		_ = conn.Close()
	}
}

// Close interrupts a wait on the listener.
func (g *Gate) Close() {
	_ = g.listener.Close()
}

// Dial sends the fake worker's readiness event and returns the open connection.
func Dial(addr, token, event string) (net.Conn, error) {
	conn, err := net.DialTimeout("tcp4", addr, time.Second)
	if err != nil {
		return nil, err
	}
	_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
	if _, err := fmt.Fprintln(conn, token, event); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

// QueuePortProbe queues the same kind of unrelated connection as the node's port discovery.
func (g *Gate) QueuePortProbe(t testing.TB, userAgent string) {
	t.Helper()
	conn, err := net.DialTimeout("tcp4", g.listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := fmt.Fprintf(conn, "GET / HTTP/1.1\r\nHost: localhost\r\nUser-Agent: %s\r\nAccept: text/html\r\nConnection: close\r\n\r\n", userAgent); err != nil {
		t.Fatal(err)
	}
}
