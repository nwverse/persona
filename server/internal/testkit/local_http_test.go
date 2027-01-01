package testkit_test

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/testkit"
)

func TestLocalHTTPOnlyBlocksExternalAndAllowsLocal(t *testing.T) {
	restore := testkit.LocalHTTPOnly()
	defer restore()

	if _, ok := http.DefaultTransport.(*http.Transport); !ok {
		t.Fatalf("http.DefaultTransport must remain *http.Transport, got %T", http.DefaultTransport)
	}

	// Local httptest HTTP and HTTPS servers continue to work.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()

	resp, err := (&http.Client{}).Get(srv.URL)
	if err != nil {
		t.Fatalf("local httptest server failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "ok" {
		t.Fatalf("unexpected local response body %q", body)
	}

	// External hostnames and non-local IP literals fail locally without leaving the machine.
	for _, target := range []string{
		"https://api.example.com/v1/models",
		"http://example.invalid/health",
		"http://192.0.2.1/v1/models",
		"http://[2001:db8::1]/v1/models",
	} {
		resp, err := (&http.Client{}).Get(target)
		if resp != nil {
			resp.Body.Close()
		}
		if !errors.Is(err, testkit.ErrExternalHTTPBlocked) {
			t.Fatalf("GET %s: err = %v, want ErrExternalHTTPBlocked", target, err)
		}
	}

	// A cloned transport that clears Proxy still blocks external hosts via DialContext.
	direct := http.DefaultTransport.(*http.Transport).Clone()
	direct.Proxy = nil
	defer direct.CloseIdleConnections()
	resp, err = (&http.Client{Transport: direct}).Get("https://api.example.com/v1/models")
	if resp != nil {
		resp.Body.Close()
	}
	if !errors.Is(err, testkit.ErrExternalHTTPBlocked) {
		t.Fatalf("cloned direct GET: err = %v, want ErrExternalHTTPBlocked", err)
	}

	// A local trap proxy must never receive a CONNECT tunnel to an external host, even when a cloned
	// transport overrides Proxy with a loopback proxy URL (as env-proxy clients do).
	var connectHits atomic.Int32
	trapProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connectHits.Add(1)
		http.Error(w, "unexpected proxy request", http.StatusBadGateway)
	}))
	defer trapProxy.Close()

	proxyURL, err := url.Parse(trapProxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxied := http.DefaultTransport.(*http.Transport).Clone()
	proxied.Proxy = http.ProxyURL(proxyURL)
	defer proxied.CloseIdleConnections()
	resp, err = (&http.Client{Transport: proxied}).Get("https://api.example.com/v1/models")
	if resp != nil {
		resp.Body.Close()
	}
	if !errors.Is(err, testkit.ErrExternalHTTPBlocked) {
		t.Fatalf("proxied HTTPS GET: err = %v, want ErrExternalHTTPBlocked", err)
	}
	if hits := connectHits.Load(); hits != 0 {
		t.Fatalf("trap proxy received %d requests for blocked external HTTPS host", hits)
	}

	// A local non-loopback interface listener (used by no_proxy regression tests) remains reachable.
	var nonLoopbackIP string
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok || ipnet.IP.IsLoopback() {
				continue
			}
			if ip4 := ipnet.IP.To4(); ip4 != nil {
				nonLoopbackIP = ip4.String()
				break
			}
		}
	}
	if nonLoopbackIP != "" {
		if ln, err := net.Listen("tcp", net.JoinHostPort(nonLoopbackIP, "0")); err == nil {
			localSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, "local-if")
			}))
			localSrv.Listener.Close()
			localSrv.Listener = ln
			localSrv.Start()
			defer localSrv.Close()

			resp, err := (&http.Client{Transport: direct}).Get(localSrv.URL)
			if err != nil {
				t.Fatalf("local interface listener %s failed: %v", localSrv.URL, err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if string(body) != "local-if" {
				t.Fatalf("unexpected local interface response %q", body)
			}
		}
	}
}
