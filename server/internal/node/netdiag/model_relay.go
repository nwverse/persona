package netdiag

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/streams"
)

const (
	modelRelayPathPrefix      = "/mr/"
	modelRelayTokenBytes      = 20
	modelRelayReadHeaderWait  = 30 * time.Second
	modelRelayShutdownTimeout = 2 * time.Second
)

var (
	modelRelayProcToken = sync.OnceValue(func() string {
		var b [6]byte
		_, _ = rand.Read(b[:])
		return hex.EncodeToString(b[:])
	})
	modelRelayStreamSeq atomic.Uint64
)

func nextModelRelayStreamID() string {
	return fmt.Sprintf("%s%s-%d", nodeproto.ModelStreamInitiatorPrefix, modelRelayProcToken(), modelRelayStreamSeq.Add(1))
}

// ModelRelayConn is the active manager connection slot used by ModelRelayProxy to open model-* streams.
// Swapping it on reconnect lets running Claude Code / Codex processes keep their stable 127.0.0.1 loopback URL
// while new requests automatically dial over the new streams.Mux.
type ModelRelayConn struct {
	mux       *streams.Mux
	peer      *rpc.Peer
	supported func() bool
}

// NewModelRelayConn constructs an immutable connection binding for ModelRelayProxy.Bind.
func NewModelRelayConn(mux *streams.Mux, peer *rpc.Peer, supported func() bool) *ModelRelayConn {
	return &ModelRelayConn{mux: mux, peer: peer, supported: supported}
}

type modelRelayRoute struct {
	provider  string
	token     string
	transport *http.Transport
	proxy     *httputil.ReverseProxy
}

// ModelRelayProxy is a process-long loopback-only HTTP reverse proxy on persona-node that forwards managed provider
// requests over the node's current authenticated streams.Mux link to the manager's model relay (#52666).
//
// Each managed provider gets an opaque random path prefix `/mr/<token>` on `127.0.0.1:0` (mirroring sourceproxy) so
// other local processes cannot guess routes, and the URL remains stable across manager reconnects. When the link
// drops, in-flight requests cleanly fail with 502/EOF (allowing CLI retry) and subsequent requests transparently dial
// on the newly bound connection without restarting the Agent session.
type ModelRelayProxy struct {
	mu         sync.Mutex
	ln         net.Listener
	srv        *http.Server
	addr       string
	closed     bool
	byProvider map[string]*modelRelayRoute
	byToken    map[string]*modelRelayRoute
	conn       atomic.Pointer[ModelRelayConn]
	logf       func(string, ...any)
}

// NewModelRelayProxy creates a lazily started ModelRelayProxy. The loopback listener is bound only on the first
// RouteURL call, so nodes that never receive a RelayViaHub provider open zero extra sockets.
func NewModelRelayProxy(logf func(string, ...any)) *ModelRelayProxy {
	return &ModelRelayProxy{logf: logf}
}

// Bind attaches the current manager connection (or nil on disconnect). Any idle pooled HTTP connections dialed over
// the previous link are closed immediately so the next request dials over the fresh streams.Mux.
func (p *ModelRelayProxy) Bind(conn *ModelRelayConn) {
	if p == nil {
		return
	}
	prev := p.conn.Swap(conn)
	if prev == conn {
		return
	}
	p.mu.Lock()
	routes := make([]*modelRelayRoute, 0, len(p.byProvider))
	for _, r := range p.byProvider {
		routes = append(routes, r)
	}
	p.mu.Unlock()
	for _, r := range routes {
		if r.transport != nil {
			r.transport.CloseIdleConnections()
		}
	}
}

// Unbind detaches conn only if it is still the active binding (safe against reconnect races where a newer Node bound
// before the older Node's defer ran).
func (p *ModelRelayProxy) Unbind(conn *ModelRelayConn) {
	if p == nil || conn == nil {
		return
	}
	if p.conn.CompareAndSwap(conn, nil) {
		p.mu.Lock()
		routes := make([]*modelRelayRoute, 0, len(p.byProvider))
		for _, r := range p.byProvider {
			routes = append(routes, r)
		}
		p.mu.Unlock()
		for _, r := range routes {
			if r.transport != nil {
				r.transport.CloseIdleConnections()
			}
		}
	}
}

// RouteURL returns the stable loopback Base URL (`http://127.0.0.1:<port>/mr/<token>`) for provider, binding the
// loopback listener lazily on first use. Returns "" if provider is empty or the proxy failed to bind/is closed.
func (p *ModelRelayProxy) RouteURL(provider string) string {
	if p == nil {
		return ""
	}
	provider = strings.TrimSpace(provider)
	if provider == "" {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ""
	}
	if err := p.ensureStartedLocked(); err != nil {
		if p.logf != nil {
			p.logf("model relay: listen loopback: %v", err)
		}
		return ""
	}
	if existing := p.byProvider[provider]; existing != nil {
		return "http://" + p.addr + modelRelayPathPrefix + existing.token
	}
	tok, err := randomModelRelayToken()
	if err != nil {
		return ""
	}
	r := p.newRoute(provider, tok)
	if p.byProvider == nil {
		p.byProvider = map[string]*modelRelayRoute{}
		p.byToken = map[string]*modelRelayRoute{}
	}
	p.byProvider[provider] = r
	p.byToken[tok] = r
	return "http://" + p.addr + modelRelayPathPrefix + tok
}

// Addr returns the bound loopback host:port, or "" before first start.
func (p *ModelRelayProxy) Addr() string {
	if p == nil {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.addr
}

// Close shuts down the loopback listener and closes all idle relay connections.
func (p *ModelRelayProxy) Close() error {
	if p == nil {
		return nil
	}
	p.conn.Store(nil)
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	srv := p.srv
	routes := make([]*modelRelayRoute, 0, len(p.byProvider))
	for _, r := range p.byProvider {
		routes = append(routes, r)
	}
	p.byProvider = nil
	p.byToken = nil
	p.mu.Unlock()
	for _, r := range routes {
		if r.transport != nil {
			r.transport.CloseIdleConnections()
		}
	}
	if srv == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), modelRelayShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		_ = srv.Close()
		return err
	}
	return nil
}

func (p *ModelRelayProxy) ensureStartedLocked() error {
	if p.srv != nil {
		return nil
	}
	ln, err := osproc.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	p.ln = ln
	p.addr = ln.Addr().String()
	p.srv = &http.Server{
		Handler:           http.HandlerFunc(p.serveHTTP),
		ReadHeaderTimeout: modelRelayReadHeaderWait,
	}
	go func() {
		_ = p.srv.Serve(ln)
	}()
	return nil
}

func (p *ModelRelayProxy) newRoute(provider, token string) *modelRelayRoute {
	prefix := modelRelayPathPrefix + token
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return p.dialStream(ctx, provider)
		},
		// Never consult node-local HTTP_PROXY/HTTPS_PROXY when dialing the in-memory streams.Mux transport.
		Proxy:               nil,
		ForceAttemptHTTP2:   false,
		MaxIdleConns:        16,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     60 * time.Second,
		DisableCompression:  true, // preserve upstream encoding / SSE framing transparently
	}
	rp := &httputil.ReverseProxy{
		FlushInterval: -1,
		Transport:     tr,
		Rewrite: func(pr *httputil.ProxyRequest) {
			cleanRest, rawRest, _ := sanitizeModelRelaySubpath(prefix, pr.In.URL.Path, pr.In.URL.RawPath, pr.In.RequestURI)
			if cleanRest == "" {
				cleanRest = "/"
			}
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = "hub-model-stream.local"
			pr.Out.URL.Path = cleanRest
			pr.Out.URL.RawPath = rawRest
			pr.Out.URL.RawQuery = pr.In.URL.RawQuery
			pr.Out.Host = "hub-model-stream.local"
		},
		ModifyResponse: func(resp *http.Response) error {
			if resp.StatusCode >= 300 && resp.StatusCode < 400 {
				if loc := strings.TrimSpace(resp.Header.Get("Location")); loc != "" {
					rewritten, ok := rewriteNodeModelRelayLocation(prefix, resp.Request.URL, loc)
					if !ok {
						return errModelRelayBadRedirect
					}
					resp.Header.Set("Location", rewritten)
				}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			status := http.StatusBadGateway
			if errors.Is(err, errModelRelayOffline) {
				status = http.StatusServiceUnavailable
			}
			http.Error(w, "model relay upstream unavailable", status)
		},
	}
	return &modelRelayRoute{
		provider:  provider,
		token:     token,
		transport: tr,
		proxy:     rp,
	}
}

var (
	errModelRelayOffline     = errors.New("model relay: manager link is not connected")
	errModelRelayBadRedirect = errors.New("model relay: unsafe redirect location")
)

// rewriteNodeModelRelayLocation maps a manager-relayed 3xx Location back into this route's `/mr/<token>` loopback
// prefix so remote clients following redirects stay inside the authenticated hub relay. External origins or unsafe
// paths are rejected fail-closed.
func rewriteNodeModelRelayLocation(prefix string, reqURL *url.URL, loc string) (string, bool) {
	if reqURL == nil {
		return "", false
	}
	parsed, err := url.Parse(loc)
	if err != nil || parsed.User != nil || parsed.Opaque != "" {
		return "", false
	}
	if parsed.Scheme != "" || parsed.Host != "" {
		if !strings.EqualFold(parsed.Scheme, reqURL.Scheme) || !strings.EqualFold(parsed.Host, reqURL.Host) {
			return "", false
		}
	}
	resolved := reqURL.ResolveReference(parsed)
	targetPath := resolved.Path
	if targetPath == "" {
		targetPath = "/"
	}
	if hasUnsafeDecodedRelaySubpath(targetPath) {
		return "", false
	}
	if resolved.RawPath != "" && hasUnsafeRawRelaySubpath(resolved.RawPath) {
		return "", false
	}
	cleanTarget := path.Clean(targetPath)
	if strings.HasSuffix(targetPath, "/") && !strings.HasSuffix(cleanTarget, "/") {
		cleanTarget += "/"
	}
	outPath := prefix + cleanTarget
	if cleanTarget == "/" {
		outPath = prefix + "/"
	}
	out := &url.URL{
		Path:     outPath,
		RawQuery: resolved.RawQuery,
		Fragment: resolved.Fragment,
	}
	return out.String(), true
}

func (p *ModelRelayProxy) dialStream(ctx context.Context, provider string) (net.Conn, error) {
	conn := p.conn.Load()
	if conn == nil || conn.mux == nil || conn.peer == nil {
		return nil, errModelRelayOffline
	}
	select {
	case <-conn.peer.Done():
		return nil, errModelRelayOffline
	default:
	}
	if conn.supported != nil && !conn.supported() {
		return nil, errors.New("model relay: connected manager does not announce " + nodeproto.ModelRelay)
	}
	id := nextModelRelayStreamID()
	if err := conn.mux.Open(id); err != nil {
		return nil, err
	}
	callCtx, cancel := context.WithTimeout(ctx, time.Duration(nodeproto.ModelRelayDialWaitSeconds)*time.Second)
	defer cancel()
	var reply nodeproto.ModelRelayDialReply
	err := conn.peer.Call(callCtx, nodeproto.MethodModelRelayDial, nodeproto.ModelRelayDial{
		ID:            nodeproto.ModelStreamID(id),
		Provider:      provider,
		StreamVersion: nodeproto.ModelStreamVersion,
	}, &reply)
	if err != nil {
		conn.mux.Abort(id, err)
		return nil, err
	}
	if reply.StreamVersion != nodeproto.ModelStreamVersion {
		conn.mux.Abort(id, errors.New("unsupported model relay stream version"))
		return nil, fmt.Errorf("model relay: unsupported stream version %d", reply.StreamVersion)
	}
	muxSide, clientSide := newModelRelayPipe()
	conn.mux.StartHalfClose(id, muxSide, false)
	return clientSide, nil
}

func (p *ModelRelayProxy) serveHTTP(w http.ResponseWriter, r *http.Request) {
	rest, ok := strings.CutPrefix(r.URL.Path, modelRelayPathPrefix)
	if !ok || rest == "" {
		http.NotFound(w, r)
		return
	}
	token := rest
	if slash := strings.IndexByte(rest, '/'); slash >= 0 {
		token = rest[:slash]
	}
	p.mu.Lock()
	var route *modelRelayRoute
	if !p.closed {
		route = p.byToken[token]
	}
	p.mu.Unlock()
	if route == nil {
		http.NotFound(w, r)
		return
	}
	prefix := modelRelayPathPrefix + token
	if _, _, valid := sanitizeModelRelaySubpath(prefix, r.URL.Path, r.URL.RawPath, r.RequestURI); !valid {
		http.Error(w, "invalid request path", http.StatusBadRequest)
		return
	}
	route.proxy.ServeHTTP(w, r)
}

func randomModelRelayToken() (string, error) {
	var b [modelRelayTokenBytes]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func sanitizeModelRelaySubpath(prefix, reqPath, rawPath, reqURI string) (cleanRest, keepRawRest string, ok bool) {
	if !strings.HasPrefix(reqPath, prefix) {
		return "", "", false
	}
	rest := strings.TrimPrefix(reqPath, prefix)
	if rest != "" && !strings.HasPrefix(rest, "/") {
		return "", "", false
	}
	if hasUnsafeDecodedRelaySubpath(rest) {
		return "", "", false
	}
	rawRest := ""
	if rawPath != "" {
		if !strings.HasPrefix(rawPath, prefix) {
			return "", "", false
		}
		rawRest = strings.TrimPrefix(rawPath, prefix)
		if rawRest != "" && !strings.HasPrefix(rawRest, "/") {
			return "", "", false
		}
		if hasUnsafeRawRelaySubpath(rawRest) {
			return "", "", false
		}
	}
	if reqURI != "" {
		uriPath := reqURI
		if q := strings.IndexByte(uriPath, '?'); q >= 0 {
			uriPath = uriPath[:q]
		}
		if !strings.HasPrefix(uriPath, prefix) {
			return "", "", false
		}
		uriRest := strings.TrimPrefix(uriPath, prefix)
		if uriRest != "" && !strings.HasPrefix(uriRest, "/") {
			return "", "", false
		}
		if hasUnsafeRawRelaySubpath(uriRest) {
			return "", "", false
		}
	}
	if rest == "" {
		return "", "", true
	}
	cleaned := path.Clean(rest)
	if cleaned == "/" {
		if rawRest != "" && rawRest != "/" {
			return "/", rawRest, true
		}
		return "", "", true
	}
	if strings.HasSuffix(rest, "/") && !strings.HasSuffix(cleaned, "/") {
		cleaned += "/"
	}
	if rawRest != "" {
		return cleaned, rawRest, true
	}
	return cleaned, "", true
}

func hasUnsafeDecodedRelaySubpath(p string) bool {
	if strings.ContainsRune(p, '\\') || strings.ContainsRune(p, 0) {
		return true
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func hasUnsafeRawRelaySubpath(raw string) bool {
	if strings.ContainsRune(raw, '\\') || strings.ContainsRune(raw, 0) {
		return true
	}
	lower := strings.ToLower(raw)
	if strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") || strings.Contains(lower, "%00") {
		return true
	}
	for _, seg := range strings.Split(raw, "/") {
		if seg == ".." {
			return true
		}
		if decoded, err := url.PathUnescape(seg); err == nil && (decoded == ".." || strings.ContainsAny(decoded, `/\`)) {
			return true
		}
	}
	return false
}

// modelRelayPipeConn is a full-duplex in-memory net.Conn + streams.HalfCloseConn pair.
type modelRelayPipeConn struct {
	r      *io.PipeReader
	w      *io.PipeWriter
	local  net.Addr
	remote net.Addr
	mu     sync.Mutex
	closed bool
}

type modelRelayPipeAddr struct{ label string }

func (a modelRelayPipeAddr) Network() string { return "hub-model-stream" }
func (a modelRelayPipeAddr) String() string  { return a.label }

func newModelRelayPipe() (*modelRelayPipeConn, *modelRelayPipeConn) {
	r1, w1 := io.Pipe()
	r2, w2 := io.Pipe()
	a := &modelRelayPipeConn{r: r1, w: w2, local: modelRelayPipeAddr{label: "mux"}, remote: modelRelayPipeAddr{label: "client"}}
	b := &modelRelayPipeConn{r: r2, w: w1, local: modelRelayPipeAddr{label: "client"}, remote: modelRelayPipeAddr{label: "mux"}}
	return a, b
}

func (c *modelRelayPipeConn) Read(p []byte) (int, error)  { return c.r.Read(p) }
func (c *modelRelayPipeConn) Write(p []byte) (int, error) { return c.w.Write(p) }
func (c *modelRelayPipeConn) CloseWrite() error           { return c.w.Close() }

func (c *modelRelayPipeConn) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	c.mu.Unlock()
	errW := c.w.Close()
	errR := c.r.Close()
	if errW != nil {
		return errW
	}
	return errR
}

func (c *modelRelayPipeConn) LocalAddr() net.Addr              { return c.local }
func (c *modelRelayPipeConn) RemoteAddr() net.Addr             { return c.remote }
func (c *modelRelayPipeConn) SetDeadline(time.Time) error      { return nil }
func (c *modelRelayPipeConn) SetReadDeadline(time.Time) error  { return nil }
func (c *modelRelayPipeConn) SetWriteDeadline(time.Time) error { return nil }
