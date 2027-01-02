package termhost

import (
	"context"
	"net"
	"slices"
	"testing"
)

// listenGreeting accepts on network address addr and writes greeting to every connection.
func listenGreeting(t *testing.T, addr, greeting string) (string, error) {
	t.Helper()
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return "", err
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = c.Write([]byte(greeting))
			_ = c.Close()
		}
	}()
	return l.Addr().String(), nil
}

// closedAddr is a loopback address with nothing listening on it.
func closedAddr(t *testing.T, host string) string {
	t.Helper()
	l, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Skipf("no %s loopback: %v", host, err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

// The live screen needs macOS's Screen Sharing: something on the port that greets like VNC.
func TestScreenSharingAtGreeting(t *testing.T) {
	listen := func(greeting string) []string {
		addr, err := listenGreeting(t, "127.0.0.1:0", greeting)
		if err != nil {
			t.Fatal(err)
		}
		return []string{addr}
	}
	ctx := context.Background()
	if !screenSharingAt(ctx, listen("RFB 003.889\n")) {
		t.Fatal("Screen Sharing")
	}
	if screenSharingAt(ctx, listen("HTTP/1.1 400 Bad Request\r\n")) {
		t.Fatal("not VNC")
	}
	if screenSharingAt(ctx, []string{closedAddr(t, "127.0.0.1")}) {
		t.Fatal("nothing there")
	}
	if screenSharingAt(ctx, nil) {
		t.Fatal("no candidates")
	}
}

// Availability probes the candidates the port relay dials, in its order (#17923): macOS Screen Sharing's
// unspecified listener on [::1] first with 127.0.0.1 kept as the fallback, every other platform IPv4 first.
func TestScreenSharingTargetsFollowRelay(t *testing.T) {
	for goos, want := range map[string][]string{
		"darwin":  {"[::1]:5900", "127.0.0.1:5900"},
		"linux":   {"127.0.0.1:5900", "[::1]:5900"},
		"windows": {"127.0.0.1:5900", "[::1]:5900"},
	} {
		if got := screenSharingTargets(goos); !slices.Equal(got, want) {
			t.Errorf("screenSharingTargets(%q) = %v, want %v", goos, got, want)
		}
	}
}

// A Mac whose Screen Sharing listens only on IPv6 is available, and with both listeners the first candidate that
// accepts decides, as it is the one the relay keeps.
func TestScreenSharingAtPrefersFirstAcceptingCandidate(t *testing.T) {
	ctx := context.Background()
	v6RFB, err := listenGreeting(t, "[::1]:0", "RFB 003.889\n")
	if err != nil {
		t.Skipf("no IPv6 loopback: %v", err)
	}
	if !screenSharingAt(ctx, []string{v6RFB, closedAddr(t, "127.0.0.1")}) {
		t.Fatal("IPv6-only Screen Sharing reported unavailable")
	}
	v4RFB, err := listenGreeting(t, "127.0.0.1:0", "RFB 003.889\n")
	if err != nil {
		t.Fatal(err)
	}
	if !screenSharingAt(ctx, []string{closedAddr(t, "::1"), v4RFB}) {
		t.Fatal("no IPv4 fallback when [::1] refuses")
	}
	v6Other, err := listenGreeting(t, "[::1]:0", "HTTP/1.1 400 Bad Request\r\n")
	if err != nil {
		t.Fatal(err)
	}
	if screenSharingAt(ctx, []string{v6Other, v4RFB}) {
		t.Fatal("a later candidate decided although the relay would keep the first that accepts")
	}
}
