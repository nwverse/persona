package devices

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/proxy"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/netproxy"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// parseConnectorProxy validates a service machine's proxy URL (http://, socks5://, or socks5h://) with an explicit
// host:port and no path, query, or fragment.
func parseConnectorProxy(raw string) (*url.URL, string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, "", i18n.Err("hub-devices_link.bad_proxy")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "socks5" && scheme != "socks5h" && scheme != "http" {
		return nil, "", i18n.Err("hub-devices_link.bad_proxy")
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return nil, "", i18n.Err("hub-devices_link.bad_proxy")
	}
	addr, err := netproxy.DialAddress(u)
	if err != nil || u.Port() == "" {
		return nil, "", i18n.Err("hub-devices_link.bad_proxy")
	}
	if _, _, err := net.SplitHostPort(u.Host); err != nil {
		return nil, "", i18n.Err("hub-devices_link.bad_proxy")
	}
	return u, addr, nil
}

func connectorProxyDialer(base *net.Dialer, proxyURL string) (func(context.Context, string, string) (net.Conn, error), error) {
	u, addr, err := parseConnectorProxy(proxyURL)
	if err != nil {
		return nil, err
	}
	if strings.EqualFold(u.Scheme, "http") {
		var authHeader string
		if u.User != nil {
			pw, _ := u.User.Password()
			authHeader = "Basic " + base64.StdEncoding.EncodeToString([]byte(u.User.Username()+":"+pw))
		}
		secrets := netproxy.ProxySecrets(proxyURL)
		return func(ctx context.Context, _ string, target string) (net.Conn, error) {
			return dialHTTPConnectProxy(ctx, base, addr, authHeader, secrets, target)
		}, nil
	}
	var auth *proxy.Auth
	if u.User != nil {
		pw, _ := u.User.Password()
		auth = &proxy.Auth{User: u.User.Username(), Password: pw}
	}
	d, err := proxy.SOCKS5("tcp", addr, auth, base)
	if err != nil {
		return nil, err
	}
	return d.(proxy.ContextDialer).DialContext, nil
}

func dialHTTPConnectProxy(ctx context.Context, base *net.Dialer, proxyAddr, authHeader string, secrets []string, target string) (net.Conn, error) {
	conn, err := base.DialContext(ctx, "tcp", proxyAddr)
	if err != nil {
		return nil, sanitizeProxyError(err, secrets)
	}
	connected := false
	closeConn := sync.OnceFunc(func() { _ = conn.Close() })
	stop := context.AfterFunc(ctx, closeConn)
	defer func() {
		stop()
		if !connected {
			closeConn()
		}
	}()

	deadline := time.Now().Add(connectorDialTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)

	req := &http.Request{
		Method: http.MethodConnect,
		URL:    &url.URL{Opaque: target},
		Host:   target,
		Header: make(http.Header),
	}
	if authHeader != "" {
		req.Header.Set("Proxy-Authorization", authHeader)
	}
	if err := req.Write(conn); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, sanitizeProxyError(fmt.Errorf("http proxy CONNECT write: %w", err), secrets)
	}

	br := bufio.NewReader(io.LimitReader(conn, 16<<10))
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, sanitizeProxyError(fmt.Errorf("http proxy CONNECT response: %w", err), secrets)
	}
	// Do not call resp.Body.Close(): http.ReadResponse wraps br without owning external resources, and draining
	// would either consume tunnel bytes on a 200 response with Content-Length/chunked framing (RFC 9110 §9.3.6)
	// or stall waiting on a refused response body before closing the connection.
	if resp.StatusCode != http.StatusOK {
		status := clip(textfmt.OneLine(sanitizeProxyText(resp.Status, secrets)), 80)
		return nil, fmt.Errorf("http proxy refused CONNECT: %s", status)
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return nil, sanitizeProxyError(err, secrets)
	}
	if !stop() {
		return nil, ctx.Err()
	}
	connected = true

	if n := br.Buffered(); n > 0 {
		pre, err := br.Peek(n)
		if err != nil {
			return nil, sanitizeProxyError(err, secrets)
		}
		buf := make([]byte, len(pre))
		copy(buf, pre)
		return &prefixedConn{Conn: conn, prefix: buf}, nil
	}
	return conn, nil
}

func sanitizeProxyText(s string, secrets []string) string {
	for _, secret := range secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "[redacted]")
		}
	}
	return s
}

func sanitizeProxyError(err error, secrets []string) error {
	if err == nil || len(secrets) == 0 {
		return err
	}
	raw := err.Error()
	clean := sanitizeProxyText(raw, secrets)
	if clean == raw {
		return err
	}
	return errors.New(clean)
}

type prefixedConn struct {
	net.Conn
	mu     sync.Mutex
	prefix []byte
}

func (c *prefixedConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	if len(c.prefix) > 0 {
		n := copy(p, c.prefix)
		c.prefix = c.prefix[n:]
		if len(c.prefix) == 0 {
			c.prefix = nil
		}
		c.mu.Unlock()
		return n, nil
	}
	c.mu.Unlock()
	return c.Conn.Read(p)
}
