package testkit

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// guardedTransport gives the test a default transport and proxy variables of its own.
func guardedTransport(t *testing.T) {
	t.Helper()
	old := http.DefaultTransport
	http.DefaultTransport = old.(*http.Transport).Clone()
	t.Cleanup(func() { http.DefaultTransport = old })
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		t.Setenv(name, "http://127.0.0.1:1")
	}
}

func TestLoopbackOnlyRefusesOtherHosts(t *testing.T) {
	guardedTransport(t)
	t.Setenv("TESTKIT_LIVE", "")
	LoopbackOnly("TESTKIT_LIVE")
	for _, name := range []string{"HTTP_PROXY", "https_proxy", "ALL_PROXY"} {
		if v, ok := os.LookupEnv(name); ok {
			t.Errorf("%s is still %q", name, v)
		}
	}

	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer local.Close()
	for name, tr := range map[string]*http.Transport{
		"default": http.DefaultTransport.(*http.Transport),
		"clone":   http.DefaultTransport.(*http.Transport).Clone(),
	} {
		tr.Proxy = nil // net/http reads the proxy variables once a process, perhaps before this test
		client := &http.Client{Transport: tr}
		res, err := client.Get(local.URL)
		if err != nil {
			t.Fatalf("%s: this computer: %v", name, err)
		}
		_ = res.Body.Close()
		res, err = client.Get("https://vendor.example.invalid/v1/models")
		if err == nil {
			_ = res.Body.Close()
		}
		if err == nil || !strings.Contains(err.Error(), "may not reach vendor.example.invalid:443") {
			t.Fatalf("%s: another host: %v", name, err)
		}
	}
}

func TestLoopbackOnlyLeavesALiveRunAlone(t *testing.T) {
	guardedTransport(t)
	t.Setenv("TESTKIT_LIVE", "1")
	LoopbackOnly("TESTKIT_OTHER", "TESTKIT_LIVE")
	if os.Getenv("HTTPS_PROXY") == "" {
		t.Error("a live run lost its proxy")
	}
	tr := http.DefaultTransport.(*http.Transport)
	tr.Proxy = nil
	res, err := (&http.Client{Transport: tr}).Get("http://vendor.example.invalid/") // .invalid never resolves
	if err == nil {
		_ = res.Body.Close()
	} else if strings.Contains(err.Error(), "may not reach") {
		t.Errorf("a live run was refused: %v", err)
	}
}

func TestOwnAddr(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1:80": true, "[::1]:80": true, "localhost:80": true,
		"192.0.2.1:443": false, "localhost.example.com:443": false, "example.com:443": false, "127.0.0.1": false,
	} {
		if got := ownAddr(addr); got != want {
			t.Errorf("ownAddr(%q) = %v, want %v", addr, got, want)
		}
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Skip(err)
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && !ownAddr(net.JoinHostPort(n.IP.String(), "80")) {
			t.Errorf("this computer's %s is refused", n.IP)
		}
	}
}
