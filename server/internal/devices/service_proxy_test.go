package devices

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/link"
)

type testConnectProxy struct {
	ln       net.Listener
	mu       sync.Mutex
	requests []string
	auths    []string
	wg       sync.WaitGroup
}

func startTestConnectProxy(t *testing.T, handle func(conn net.Conn, req *http.Request)) *testConnectProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen proxy: %v", err)
	}
	p := &testConnectProxy{ln: ln}
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			p.wg.Add(1)
			go func(c net.Conn) {
				defer p.wg.Done()
				defer c.Close()
				req, err := http.ReadRequest(bufio.NewReader(c))
				if err != nil {
					return
				}
				p.mu.Lock()
				p.requests = append(p.requests, req.Method+" "+req.Host)
				p.auths = append(p.auths, req.Header.Get("Proxy-Authorization"))
				p.mu.Unlock()
				handle(c, req)
			}(conn)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		p.wg.Wait()
	})
	return p
}

func tunnelTCP(client net.Conn, target string) {
	up, err := net.DialTimeout("tcp", target, 5*time.Second)
	if err != nil {
		_, _ = io.WriteString(client, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n")
		return
	}
	defer up.Close()
	_, _ = io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n")
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(up, client); done <- struct{}{} }()
	go func() { _, _ = io.Copy(client, up); done <- struct{}{} }()
	<-done
}

func TestConnectorTransportHTTPConnectProxyAndPinning(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != link.ConnectorInfoPath {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"machine":"example-service","version":"via-http-proxy"}`)
	}))
	defer srv.Close()
	fp := link.Pin(srv.Certificate())
	targetAddr := strings.TrimPrefix(srv.URL, "https://")

	t.Run("no_auth_tls_pin_succeeds_and_wrong_pin_fails", func(t *testing.T) {
		p := startTestConnectProxy(t, func(c net.Conn, req *http.Request) {
			if req.Method != http.MethodConnect {
				_, _ = io.WriteString(c, "HTTP/1.1 405 Method Not Allowed\r\n\r\n")
				return
			}
			tunnelTCP(c, req.Host)
		})
		tr, err := connectorTransport(fp, "HTTP://"+p.ln.Addr().String())
		if err != nil {
			t.Fatalf("connectorTransport: %v", err)
		}
		defer tr.CloseIdleConnections()

		resp, err := connectorClient(tr).Get(srv.URL + link.ConnectorInfoPath)
		if err != nil {
			t.Fatalf("GET via HTTP proxy: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "via-http-proxy") {
			t.Fatalf("unexpected response: status=%d body=%q", resp.StatusCode, string(body))
		}
		p.mu.Lock()
		gotReq, gotAuth := append([]string(nil), p.requests...), append([]string(nil), p.auths...)
		p.mu.Unlock()
		if len(gotReq) != 1 || gotReq[0] != "CONNECT "+targetAddr || gotAuth[0] != "" {
			t.Fatalf("proxy saw req=%v auth=%v, want CONNECT %s without auth", gotReq, gotAuth, targetAddr)
		}

		badPinTr, err := connectorTransport("wrong-pin", "http://"+p.ln.Addr().String()+"/")
		if err != nil {
			t.Fatalf("connectorTransport wrong pin: %v", err)
		}
		defer badPinTr.CloseIdleConnections()
		if resp, err := connectorClient(badPinTr).Get(srv.URL + link.ConnectorInfoPath); !errors.Is(err, errConnectorPin) {
			if resp != nil {
				_ = resp.Body.Close()
			}
			t.Fatalf("wrong pin error = %v, want errConnectorPin", err)
		}
	})

	t.Run("basic_auth_success_and_failure_redacted", func(t *testing.T) {
		const user, pass = "corp-user", "s3cret-pass-99"
		wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
		p := startTestConnectProxy(t, func(c net.Conn, req *http.Request) {
			if req.Header.Get("Proxy-Authorization") != wantAuth {
				// Deliberately echo credentials in the reason phrase to verify redaction.
				_, _ = fmt.Fprintf(c, "HTTP/1.1 407 Proxy Authentication Required (%s)\r\nContent-Length: 0\r\n\r\n", req.Header.Get("Proxy-Authorization"))
				return
			}
			tunnelTCP(c, req.Host)
		})

		okTr, err := connectorTransport(fp, fmt.Sprintf("http://%s:%s@%s", user, pass, p.ln.Addr().String()))
		if err != nil {
			t.Fatalf("connectorTransport auth: %v", err)
		}
		defer okTr.CloseIdleConnections()
		resp, err := connectorClient(okTr).Get(srv.URL + link.ConnectorInfoPath)
		if err != nil {
			t.Fatalf("GET via authed HTTP proxy: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200", resp.StatusCode)
		}

		const wrongPass = "wrong-s3cret-77"
		badTr, err := connectorTransport(fp, fmt.Sprintf("http://%s:%s@%s", user, wrongPass, p.ln.Addr().String()))
		if err != nil {
			t.Fatalf("connectorTransport wrong auth: %v", err)
		}
		defer badTr.CloseIdleConnections()
		if resp, err := connectorClient(badTr).Get(srv.URL + link.ConnectorInfoPath); err == nil {
			_ = resp.Body.Close()
			t.Fatal("expected 407 refusal with wrong proxy password")
		} else {
			msg := err.Error()
			wrongBasic := base64.StdEncoding.EncodeToString([]byte(user + ":" + wrongPass))
			if !strings.Contains(msg, "407") {
				t.Fatalf("error = %q, want 407", msg)
			}
			for _, leak := range []string{wrongPass, wrongBasic} {
				if strings.Contains(msg, leak) {
					t.Fatalf("proxy error leaked secret %q: %q", leak, msg)
				}
			}
		}
	})

	t.Run("non_200_refusals_are_rejected_and_redacted", func(t *testing.T) {
		const user, pass = "alice", "my-secret-pw"
		for _, tc := range []struct {
			code   int
			status string
		}{
			{http.StatusForbidden, "403 Forbidden for " + user + ":" + pass},
			{http.StatusProxyAuthRequired, "407 Proxy Auth Required " + pass},
			{http.StatusBadGateway, "502 Bad Gateway"},
		} {
			t.Run(fmt.Sprintf("%d", tc.code), func(t *testing.T) {
				p := startTestConnectProxy(t, func(c net.Conn, _ *http.Request) {
					_, _ = fmt.Fprintf(c, "HTTP/1.1 %s\r\nContent-Length: 0\r\n\r\n", tc.status)
				})
				tr, err := connectorTransport(fp, fmt.Sprintf("http://%s:%s@%s", user, pass, p.ln.Addr().String()))
				if err != nil {
					t.Fatalf("connectorTransport: %v", err)
				}
				defer tr.CloseIdleConnections()
				resp, err := connectorClient(tr).Get(srv.URL + link.ConnectorInfoPath)
				if err == nil {
					_ = resp.Body.Close()
					t.Fatalf("expected error for %d", tc.code)
				}
				msg := err.Error()
				if !strings.Contains(msg, fmt.Sprintf("%d", tc.code)) {
					t.Fatalf("error = %q, want status %d", msg, tc.code)
				}
				if strings.Contains(msg, pass) {
					t.Fatalf("error leaked password: %q", msg)
				}
			})
		}

		t.Run("multi_space_and_clipped_password_redacted_before_normalize", func(t *testing.T) {
			const encodedPass = "s3cret%20%20pass-long-tail"
			const decodedPass = "s3cret  pass-long-tail"
			for _, tc := range []struct {
				name   string
				status string
			}{
				{
					name:   "double_space_password",
					status: "407 Proxy Auth Required " + decodedPass,
				},
				{
					name:   "password_spanning_clip_boundary",
					status: "403 " + strings.Repeat("x", 70) + " " + decodedPass,
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					p := startTestConnectProxy(t, func(c net.Conn, _ *http.Request) {
						_, _ = fmt.Fprintf(c, "HTTP/1.1 %s\r\nContent-Length: 0\r\n\r\n", tc.status)
					})
					tr, err := connectorTransport(fp, fmt.Sprintf("http://%s:%s@%s", user, encodedPass, p.ln.Addr().String()))
					if err != nil {
						t.Fatalf("connectorTransport: %v", err)
					}
					defer tr.CloseIdleConnections()
					resp, err := connectorClient(tr).Get(srv.URL + link.ConnectorInfoPath)
					if err == nil {
						_ = resp.Body.Close()
						t.Fatal("expected refusal error")
					}
					msg := err.Error()
					for _, leak := range []string{"s3cret", "pass-long-tail"} {
						if strings.Contains(msg, leak) {
							t.Fatalf("error leaked credential fragment %q: %q", leak, msg)
						}
					}
				})
			}
		})
	})
}

func TestConnectorTransportHTTPConnectContextCancel(t *testing.T) {
	accepted := make(chan struct{})
	release := make(chan struct{})
	p := startTestConnectProxy(t, func(_ net.Conn, _ *http.Request) {
		close(accepted)
		<-release
	})
	t.Cleanup(func() { close(release) })

	tr, err := connectorTransport("unused-pin", "http://"+p.ln.Addr().String())
	if err != nil {
		t.Fatalf("connectorTransport: %v", err)
	}
	defer tr.CloseIdleConnections()

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-accepted
		cancel()
	}()
	start := time.Now()
	conn, err := tr.DialTLSContext(ctx, "tcp", "127.0.0.1:443")
	if err == nil {
		_ = conn.Close()
		t.Fatal("expected canceled CONNECT to fail")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("CONNECT cancel took %s, want immediate abort", elapsed)
	}
}

func TestHTTPConnectPreservesBufferedBytesAfter200(t *testing.T) {
	// Simulate a proxy that sends the 200 CONNECT response and the first tunnel bytes in a single TCP write,
	// so bufio.Reader buffers trailing payload bytes beyond \r\n\r\n.
	const prefixPayload = "TLS-OR-BANNER-PREFIX"
	const suffixPayload = "-REST-OF-STREAM"
	p := startTestConnectProxy(t, func(c net.Conn, _ *http.Request) {
		_, _ = io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n"+prefixPayload)
		_, _ = io.WriteString(c, suffixPayload)
	})

	base := &net.Dialer{Timeout: 5 * time.Second}
	dial, err := connectorProxyDialer(base, "http://"+p.ln.Addr().String())
	if err != nil {
		t.Fatalf("connectorProxyDialer: %v", err)
	}
	conn, err := dial(t.Context(), "tcp", "target.example:443")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	// Read in small chunks to verify prefixedConn drains buffered bytes cleanly before reading the underlying conn.
	var out strings.Builder
	buf := make([]byte, 5)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			out.Write(buf[:n])
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("read: %v", err)
		}
	}
	if got, want := out.String(), prefixPayload+suffixPayload; got != want {
		t.Fatalf("tunnel bytes = %q, want %q", got, want)
	}
}

func TestHTTPConnectDoesNotDrainResponseBodies(t *testing.T) {
	t.Run("200_with_content_length_does_not_consume_tunnel_bytes", func(t *testing.T) {
		const payload = "FIRST-TUNNEL-FRAME"
		p := startTestConnectProxy(t, func(c net.Conn, _ *http.Request) {
			_, _ = io.WriteString(c, "HTTP/1.1 200 Connection Established\r\nContent-Length: 999\r\n\r\n"+payload)
		})
		base := &net.Dialer{Timeout: 5 * time.Second}
		dial, err := connectorProxyDialer(base, "http://"+p.ln.Addr().String())
		if err != nil {
			t.Fatalf("connectorProxyDialer: %v", err)
		}
		conn, err := dial(t.Context(), "tcp", "target.example:443")
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		defer conn.Close()
		got, err := io.ReadAll(conn)
		if err != nil {
			t.Fatalf("ReadAll: %v", err)
		}
		if string(got) != payload {
			t.Fatalf("tunnel payload = %q, want %q", string(got), payload)
		}
	})

	t.Run("non_200_with_unwritten_body_fails_immediately", func(t *testing.T) {
		release := make(chan struct{})
		p := startTestConnectProxy(t, func(c net.Conn, _ *http.Request) {
			_, _ = io.WriteString(c, "HTTP/1.1 403 Forbidden\r\nContent-Length: 4096\r\n\r\n")
			<-release
		})
		t.Cleanup(func() { close(release) })

		base := &net.Dialer{Timeout: 5 * time.Second}
		dial, err := connectorProxyDialer(base, "http://"+p.ln.Addr().String())
		if err != nil {
			t.Fatalf("connectorProxyDialer: %v", err)
		}
		start := time.Now()
		conn, err := dial(t.Context(), "tcp", "target.example:443")
		if err == nil {
			_ = conn.Close()
			t.Fatal("expected 403 refusal")
		}
		if !strings.Contains(err.Error(), "403") {
			t.Fatalf("err = %v, want 403", err)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("403 refusal took %s, want immediate return without draining body", elapsed)
		}
	})
}

func TestHTTPConnectPreservesBufferedServerHelloForTLS(t *testing.T) {
	// End-to-end verification that even when the proxy writes the 200 header and early upstream TLS bytes
	// together, TLS handshake with public-key pinning succeeds without losing bytes.
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()
	fp := link.Pin(srv.Certificate())

	// Also verify connectorTransport sets ALPN http/1.1 through the HTTP CONNECT tunnel.
	alpnCh := make(chan string, 1)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	tlsSrvCfg := srv.TLS.Clone()
	tlsSrvCfg.NextProtos = []string{"h2", "http/1.1"}
	go func() {
		raw, err := ln.Accept()
		if err != nil {
			return
		}
		defer raw.Close()
		tc := tls.Server(raw, tlsSrvCfg)
		if err := tc.Handshake(); err != nil {
			return
		}
		alpnCh <- tc.ConnectionState().NegotiatedProtocol
		if _, err := http.ReadRequest(bufio.NewReader(tc)); err != nil {
			return
		}
		_, _ = io.WriteString(tc, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
	}()

	p := startTestConnectProxy(t, func(c net.Conn, req *http.Request) {
		tunnelTCP(c, req.Host)
	})
	tr, err := connectorTransport(fp, "http://"+p.ln.Addr().String())
	if err != nil {
		t.Fatalf("connectorTransport: %v", err)
	}
	defer tr.CloseIdleConnections()

	resp, err := connectorClient(tr).Get("https://" + ln.Addr().String() + "/check")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	_ = resp.Body.Close()
	if got := <-alpnCh; got != "http/1.1" {
		t.Fatalf("negotiated ALPN = %q, want http/1.1", got)
	}
}

func TestConnectorTransportRejectsInvalidProxyURLs(t *testing.T) {
	for _, ok := range []string{
		"http://192.0.2.5:3128",
		"HTTP://user:pass@proxy.example:3128",
		"http://[2001:db8::5]:3128/",
		"socks5://192.0.2.5:1080",
		"SOCKS5H://user:pass@[2001:db8::5]:1080",
	} {
		if _, err := connectorTransport("fp", ok); err != nil {
			t.Errorf("connectorTransport(%q) failed: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"https://192.0.2.5:3128",
		"ftp://192.0.2.5:21",
		"http://192.0.2.5",
		"http://proxy.example",
		"http://192.0.2.5:",
		"http://192.0.2.5:0",
		"http://192.0.2.5:70000",
		"http://:3128",
		"http://",
		"http://192.0.2.5:3128/path",
		"http://192.0.2.5:3128?q=1",
		"http://192.0.2.5:3128#frag",
		"http:192.0.2.5:3128",
		"socks5://proxy",
		"socks5://192.0.2.5:1080/path",
		"socks5h://192.0.2.5:1080?x=1",
		"192.0.2.5:3128",
		"http://user:s3cret@192.0.2.5/bad",
	} {
		if _, err := connectorTransport("fp", bad); err == nil {
			t.Errorf("connectorTransport(%q) succeeded, want error", bad)
		} else if strings.Contains(err.Error(), "s3cret") {
			t.Errorf("connectorTransport(%q) leaked secret in error: %v", bad, err)
		}
	}
}
