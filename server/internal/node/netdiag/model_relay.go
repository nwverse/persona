package netdiag

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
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
	modelRelayTokenHexLen     = modelRelayTokenBytes * 2
	modelRelayMaxRoutes       = 256
	modelRelayMaxStateBytes   = 1 << 20
	modelRelayReadHeaderWait  = 30 * time.Second
	modelRelayShutdownTimeout = 2 * time.Second
	// modelRelayGzipMinBytes is the minimum uncompressed request body size before the node applies hop-by-hop gzip
	// compression across streams.Mux when negotiated with the manager (#53158).
	modelRelayGzipMinBytes = 4 << 10
	// modelRelayGzipBufLimit caps eager single-request gzip buffering on the node so huge bodies switch to streaming
	// gzip instead of consuming unbounded RAM.
	modelRelayGzipBufLimit = 8 << 20
)

// ModelRelayStateFile is the per-node runtime file name under the resident coordination directory (`run/`)
// that preserves the loopback port and opaque provider->token routes across persona-node restarts (#53041).
const ModelRelayStateFile = "model-relay.json"

type modelRelayDiskState struct {
	Port   int               `json:"port"`
	Routes map[string]string `json:"routes"`
}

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
	// bodyEnc caches the hop-by-hop request body encoding negotiated on this exact manager connection
	// (0 = not yet probed, 1 = ModelRelayBodyEncodingGzip, -1 = none/unsupported).
	bodyEnc atomic.Int32

	// transports holds per-provider HTTP/1.1 connection pools scoped strictly to this ModelRelayConn so a request's
	// compression decision, pooled keep-alive socket, and fresh dialStreamOnConn calls are bound to the same manager link.
	trMu       sync.Mutex
	transports map[string]*http.Transport
}

// NewModelRelayConn constructs an immutable connection binding for ModelRelayProxy.Bind.
func NewModelRelayConn(mux *streams.Mux, peer *rpc.Peer, supported func() bool) *ModelRelayConn {
	return &ModelRelayConn{mux: mux, peer: peer, supported: supported}
}

func (c *ModelRelayConn) negotiatedBodyEncoding() (nodeproto.ModelRelayBodyEncoding, bool) {
	if c == nil {
		return nodeproto.ModelRelayBodyEncodingNone, false
	}
	switch c.bodyEnc.Load() {
	case 1:
		return nodeproto.ModelRelayBodyEncodingGzip, true
	case -1:
		return nodeproto.ModelRelayBodyEncodingNone, true
	default:
		return nodeproto.ModelRelayBodyEncodingNone, false
	}
}

func (c *ModelRelayConn) recordNegotiatedBodyEncoding(enc nodeproto.ModelRelayBodyEncoding) {
	if c == nil {
		return
	}
	switch enc.Normalize() {
	case nodeproto.ModelRelayBodyEncodingGzip:
		c.bodyEnc.Store(1)
	case nodeproto.ModelRelayBodyEncodingNone, nodeproto.ModelRelayBodyEncodingUnknown:
		// Any absent or unrecognized future encoding falls back safely to plain uncompressed bodies.
		c.bodyEnc.Store(-1)
	}
}

func (c *ModelRelayConn) transportFor(provider string) *http.Transport {
	c.trMu.Lock()
	defer c.trMu.Unlock()
	if tr := c.transports[provider]; tr != nil {
		return tr
	}
	if c.transports == nil {
		c.transports = make(map[string]*http.Transport)
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if pre, ok := ctx.Value(modelRelayDialedConnKey{}).(func(context.Context, string, string) (net.Conn, error)); ok && pre != nil {
				return pre(ctx, network, addr)
			}
			return dialModelRelayStreamOnConn(ctx, c, provider)
		},
		// Never consult node-local HTTP_PROXY/HTTPS_PROXY when dialing the in-memory streams.Mux transport.
		Proxy:               nil,
		ForceAttemptHTTP2:   false,
		MaxIdleConns:        16,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     60 * time.Second,
		DisableCompression:  true, // preserve upstream encoding / SSE framing transparently
	}
	c.transports[provider] = tr
	return tr
}

func (c *ModelRelayConn) closeIdleTransports() {
	if c == nil {
		return
	}
	c.trMu.Lock()
	trs := make([]*http.Transport, 0, len(c.transports))
	for _, tr := range c.transports {
		trs = append(trs, tr)
	}
	c.trMu.Unlock()
	for _, tr := range trs {
		tr.CloseIdleConnections()
	}
}

type modelRelayRoute struct {
	provider string
	token    string
	proxy    *httputil.ReverseProxy
}

// ModelRelayProxy is a process-long loopback-only HTTP reverse proxy on persona-node that forwards managed provider
// requests over the node's current authenticated streams.Mux link to the manager's model relay (#52666, #53041).
//
// Each managed provider gets an opaque random path prefix `/mr/<token>` on `127.0.0.1` (mirroring sourceproxy) so
// other local processes cannot guess routes, and the URL remains stable across manager reconnects and persona-node
// restarts. When a persistence path is configured, the bound port and provider->token map (no credentials) are stored
// atomically at mode 0600 and restored automatically on startup so already-running Agent sessions keep working even
// before a fresh RouteURL call. When the link drops, in-flight requests cleanly fail with 502/EOF (allowing CLI retry)
// and subsequent requests transparently dial on the newly bound connection without restarting the Agent session.
type ModelRelayProxy struct {
	mu          sync.Mutex
	persistMu   sync.Mutex
	statePath   string
	savedPort   int
	ln          net.Listener
	srv         *http.Server
	addr        string
	port        int
	closed      bool
	byProvider  map[string]*modelRelayRoute
	byToken     map[string]*modelRelayRoute
	conn        atomic.Pointer[ModelRelayConn]
	logf        func(string, ...any)
	active      int
	activeIdle  chan struct{}
	paused      bool
	onIdleState func()
}

// NewModelRelayProxy creates an in-memory, lazily started ModelRelayProxy. The loopback listener is bound only on the
// first RouteURL call, so nodes that never receive a RelayViaHub provider open zero extra sockets.
func NewModelRelayProxy(logf func(string, ...any)) *ModelRelayProxy {
	return NewModelRelayProxyWithState("", logf)
}

// NewModelRelayProxyWithState creates a ModelRelayProxy backed by statePath (mode 0600, atomic rename) when non-empty.
//
// Laziness is preserved: if statePath does not exist or has no valid persisted routes, no socket is bound and no file
// is created until the first RouteURL call. If statePath already holds valid persisted routes from an earlier run, the
// routes are loaded immediately and the loopback listener is bound eagerly (trying the saved 127.0.0.1:<port> first
// before falling back to 127.0.0.1:0) so surviving Agent processes can send requests as soon as the manager link
// reconnects without waiting for another RouteURL call.
func NewModelRelayProxyWithState(statePath string, logf func(string, ...any)) *ModelRelayProxy {
	p := &ModelRelayProxy{
		statePath: statePath,
		logf:      logf,
	}
	if statePath != "" {
		p.loadPersistedStateLocked()
	}
	if len(p.byProvider) > 0 {
		if portChanged, err := p.ensureStartedLocked(); err != nil {
			if p.logf != nil {
				p.logf("model relay: restore loopback listener: %v", err)
			}
		} else if portChanged {
			p.persistCurrent()
		}
	}
	return p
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
	var persistPort bool
	p.mu.Lock()
	if conn != nil && !p.closed && p.srv == nil && len(p.byProvider) > 0 {
		var err error
		persistPort, err = p.ensureStartedLocked()
		if err != nil && p.logf != nil {
			p.logf("model relay: restore loopback listener on bind: %v", err)
		}
	}
	p.mu.Unlock()
	if persistPort {
		p.persistCurrent()
	}
	prev.closeIdleTransports()
}

// Unbind detaches conn only if it is still the active binding (safe against reconnect races where a newer Node bound
// before the older Node's defer ran).
func (p *ModelRelayProxy) Unbind(conn *ModelRelayConn) {
	if p == nil || conn == nil {
		return
	}
	if p.conn.CompareAndSwap(conn, nil) {
		conn.closeIdleTransports()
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
	if p.closed {
		p.mu.Unlock()
		return ""
	}
	portChanged, err := p.ensureStartedLocked()
	if err != nil {
		p.mu.Unlock()
		if p.logf != nil {
			p.logf("model relay: listen loopback: %v", err)
		}
		return ""
	}
	if existing := p.byProvider[provider]; existing != nil {
		url := "http://" + p.addr + modelRelayPathPrefix + existing.token
		p.mu.Unlock()
		if portChanged {
			p.persistCurrent()
		}
		return url
	}
	if p.byProvider != nil && len(p.byProvider) >= modelRelayMaxRoutes {
		p.mu.Unlock()
		return ""
	}
	var tok string
	for range 8 {
		candidate, err := randomModelRelayToken()
		if err != nil {
			p.mu.Unlock()
			return ""
		}
		if p.byToken == nil || p.byToken[candidate] == nil {
			tok = candidate
			break
		}
	}
	if tok == "" {
		p.mu.Unlock()
		return ""
	}
	r := p.newRoute(provider, tok)
	if p.byProvider == nil {
		p.byProvider = map[string]*modelRelayRoute{}
		p.byToken = map[string]*modelRelayRoute{}
	}
	p.byProvider[provider] = r
	p.byToken[tok] = r
	url := "http://" + p.addr + modelRelayPathPrefix + tok
	shouldPersist := p.statePath != ""
	p.mu.Unlock()
	if shouldPersist {
		p.persistCurrent()
	}
	return url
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
	prev := p.conn.Swap(nil)
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		prev.closeIdleTransports()
		return nil
	}
	p.closed = true
	srv := p.srv
	p.byProvider = nil
	p.byToken = nil
	p.mu.Unlock()
	prev.closeIdleTransports()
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

func (p *ModelRelayProxy) ensureStartedLocked() (portChanged bool, err error) {
	if p.srv != nil {
		return false, nil
	}
	var ln net.Listener
	if p.savedPort > 0 && p.savedPort <= 65535 {
		ln, err = osproc.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(p.savedPort)))
		if err != nil && p.logf != nil {
			p.logf("model relay: saved port 127.0.0.1:%d unavailable (%v); falling back to ephemeral port", p.savedPort, err)
		}
	}
	if ln == nil {
		ln, err = osproc.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return false, err
		}
	}
	_, port, ok := loopbackListenerHostPort(ln)
	if !ok {
		_ = ln.Close()
		return false, errors.New("model relay: listener address is not loopback TCP")
	}
	p.startWithListenerLocked(ln, port)
	// Reject symlinks or directories when persisting; writeDiskState replaces regular files atomically.
	if p.statePath != "" && len(p.byProvider) > 0 && port != p.savedPort {
		return true, nil
	}
	return false, nil
}

func (p *ModelRelayProxy) startWithListenerLocked(ln net.Listener, port int) {
	p.ln = ln
	p.port = port
	p.addr = ln.Addr().String()
	p.srv = &http.Server{
		Handler:           http.HandlerFunc(p.serveHTTP),
		ReadHeaderTimeout: modelRelayReadHeaderWait,
	}
	go func() {
		_ = p.srv.Serve(ln)
	}()
}

func loopbackListenerHostPort(ln net.Listener) (string, int, bool) {
	if ln == nil || ln.Addr() == nil {
		return "", 0, false
	}
	host, portStr, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		return "", 0, false
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, false
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return "", 0, false
	}
	return host, port, true
}

func validModelRelayToken(tok string) bool {
	if len(tok) != modelRelayTokenHexLen {
		return false
	}
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func (p *ModelRelayProxy) loadPersistedStateLocked() {
	info, err := os.Lstat(p.statePath)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > modelRelayMaxStateBytes {
		return
	}
	raw, err := os.ReadFile(p.statePath)
	if err != nil {
		return
	}
	var disk modelRelayDiskState
	if err := json.Unmarshal(raw, &disk); err != nil {
		return
	}
	if disk.Port >= 1 && disk.Port <= 65535 {
		p.savedPort = disk.Port
	}
	if len(disk.Routes) == 0 {
		return
	}
	byProvider := make(map[string]*modelRelayRoute, min(len(disk.Routes), modelRelayMaxRoutes))
	byToken := make(map[string]*modelRelayRoute, min(len(disk.Routes), modelRelayMaxRoutes))
	keys := make([]string, 0, len(disk.Routes))
	for k := range disk.Routes {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, rawKey := range keys {
		if len(byProvider) >= modelRelayMaxRoutes {
			break
		}
		tok := disk.Routes[rawKey]
		provider := strings.TrimSpace(rawKey)
		if provider == "" || !validModelRelayToken(tok) {
			continue
		}
		if byProvider[provider] != nil || byToken[tok] != nil {
			continue
		}
		r := p.newRoute(provider, tok)
		byProvider[provider] = r
		byToken[tok] = r
	}
	if len(byProvider) > 0 {
		p.byProvider = byProvider
		p.byToken = byToken
	}
}

func (p *ModelRelayProxy) snapshotDiskStateLocked() modelRelayDiskState {
	routes := make(map[string]string, len(p.byProvider))
	for provider, r := range p.byProvider {
		if r != nil && provider != "" && validModelRelayToken(r.token) {
			routes[provider] = r.token
		}
	}
	return modelRelayDiskState{
		Port:   p.port,
		Routes: routes,
	}
}

func (p *ModelRelayProxy) persistCurrent() {
	if p.statePath == "" {
		return
	}
	p.persistMu.Lock()
	defer p.persistMu.Unlock()
	p.mu.Lock()
	if p.closed || p.port <= 0 || len(p.byProvider) == 0 {
		p.mu.Unlock()
		return
	}
	snap := p.snapshotDiskStateLocked()
	p.savedPort = snap.Port
	p.mu.Unlock()
	p.writeDiskState(snap)
}

func (p *ModelRelayProxy) writeDiskState(snap modelRelayDiskState) {
	if info, err := os.Lstat(p.statePath); err == nil && !info.Mode().IsRegular() {
		return
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		return
	}
	dir := filepath.Dir(p.statePath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".model-relay-*.tmp")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return
	}
	if err := tmp.Close(); err != nil {
		return
	}
	if err := os.Rename(tmpName, p.statePath); err == nil {
		cleanup = false
	}
}

func (p *ModelRelayProxy) newRoute(provider, token string) *modelRelayRoute {
	prefix := modelRelayPathPrefix + token
	rp := &httputil.ReverseProxy{
		FlushInterval: -1,
		Transport:     &modelRelayCompressionTransport{proxy: p, provider: provider},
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
			// Strip any spoofed internal hop-by-hop marker from the loopback client before transport decides compression.
			pr.Out.Header.Del(nodeproto.ModelRelayBodyEncodingHeader)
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
		provider: provider,
		token:    token,
		proxy:    rp,
	}
}

type modelRelayDialedConnKey struct{}

// modelRelayCompressionTransport routes each request through the active ModelRelayConn's own per-provider
// http.Transport so that hop-by-hop gzip negotiation and the actual stream dial are strictly bound to the exact same
// manager connection (#53158). If a reconnect swaps p.conn before or during a request, the request never reuses an old
// connection's positive gzip negotiation on a newly connected older manager.
type modelRelayCompressionTransport struct {
	proxy    *ModelRelayProxy
	provider string
}

func (t *modelRelayCompressionTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req.Header.Del(nodeproto.ModelRelayBodyEncodingHeader)
	conn := t.proxy.conn.Load()
	if conn == nil {
		return nil, errModelRelayOffline
	}
	if !shouldConsiderModelRelayBodyCompression(req) {
		return conn.transportFor(t.provider).RoundTrip(req)
	}

	return t.roundTripCompressible(req, conn)
}

func (t *modelRelayCompressionTransport) roundTripCompressible(req *http.Request, conn *ModelRelayConn) (*http.Response, error) {
	// If the captured connection was already superseded or closed before we compress/dial, re-read the live connection
	// once so negotiation runs fresh against the replacement manager instead of reusing stale state.
	if live := t.proxy.conn.Load(); live != conn {
		if live == nil {
			return nil, errModelRelayOffline
		}
		conn = live
	}

	tr := conn.transportFor(t.provider)
	enc, known := conn.negotiatedBodyEncoding()
	if known {
		if enc != nodeproto.ModelRelayBodyEncodingGzip {
			return tr.RoundTrip(req)
		}
		return t.roundTripWithGzip(tr, req, false)
	}

	// First compressible request on this exact manager connection: dial the stream on conn up front so we know from
	// ModelRelayDialReply whether this manager accepted gzip before writing HTTP headers, then hand that exact stream
	// net.Conn to conn's own http.Transport.
	streamConn, err := dialModelRelayStreamOnConn(req.Context(), conn, t.provider)
	if err != nil {
		// If conn closed right as a reconnect bound a newer ModelRelayConn, renegotiate once on the fresh connection.
		if errors.Is(err, errModelRelayOffline) {
			if replacement := t.proxy.conn.Load(); replacement != nil && replacement != conn {
				return t.roundTripCompressible(req, replacement)
			}
		}
		return nil, err
	}
	var claimed atomic.Bool
	defer func() {
		if !claimed.Load() {
			_ = streamConn.Close()
		}
	}()
	dialOnce := func(ctx context.Context, _, _ string) (net.Conn, error) {
		if claimed.CompareAndSwap(false, true) {
			return streamConn, nil
		}
		return dialModelRelayStreamOnConn(ctx, conn, t.provider)
	}
	req = req.WithContext(context.WithValue(req.Context(), modelRelayDialedConnKey{}, dialOnce))
	enc, _ = conn.negotiatedBodyEncoding()
	if enc != nodeproto.ModelRelayBodyEncodingGzip {
		tr.CloseIdleConnections()
		return tr.RoundTrip(req)
	}
	return t.roundTripWithGzip(tr, req, true)
}

func (t *modelRelayCompressionTransport) roundTripWithGzip(tr *http.Transport, req *http.Request, preDialed bool) (*http.Response, error) {
	compressedReq, cleanup, err := compressModelRelayRequestBody(req)
	if cleanup != nil {
		defer cleanup()
	}
	if err != nil {
		return nil, err
	}
	if preDialed {
		// Ensure conn's http.Transport calls DialContext (claiming the pre-dialed streamConn) even if an idle socket
		// existed from an earlier non-compressible request on this same ModelRelayConn.
		tr.CloseIdleConnections()
	}
	return tr.RoundTrip(compressedReq)
}

func shouldConsiderModelRelayBodyCompression(req *http.Request) bool {
	if req == nil || req.Body == nil || req.Body == http.NoBody {
		return false
	}
	if isNodeModelRelayUpgrade(req) {
		return false
	}
	// Preserve client-supplied Content-Encoding (e.g., already gzip/br/zstd) untouched.
	if strings.TrimSpace(req.Header.Get("Content-Encoding")) != "" {
		return false
	}
	// Known-small bodies skip gzip overhead. Unknown length (-1, e.g., chunked) is inspected via a small prefix read.
	if req.ContentLength >= 0 && req.ContentLength < modelRelayGzipMinBytes {
		return false
	}
	return true
}

func isNodeModelRelayUpgrade(req *http.Request) bool {
	if strings.TrimSpace(req.Header.Get("Upgrade")) != "" {
		return true
	}
	for _, v := range req.Header.Values("Connection") {
		for _, tok := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(tok), "upgrade") {
				return true
			}
		}
	}
	return false
}

// compressModelRelayRequestBody applies hop-by-hop gzip compression to req.Body when it meets the minimum size
// threshold. For bounded bodies (<= modelRelayGzipBufLimit), it compresses into a memory buffer with exact ContentLength
// (skipping compression if compressed bytes are not smaller); for larger or slow-streaming chunked bodies it pipes
// through a streaming gzip.Writer without holding the full body in memory.
func compressModelRelayRequestBody(req *http.Request) (*http.Request, func(), error) {
	origBody := req.Body
	// Read up to modelRelayGzipMinBytes first so unknown-length tiny chunked bodies skip compression cleanly.
	var probe [modelRelayGzipMinBytes]byte
	n, err := io.ReadFull(origBody, probe[:])
	if err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			// Total body is strictly smaller than modelRelayGzipMinBytes: forward uncompressed with exact length.
			out := req.Clone(req.Context())
			raw := append([]byte(nil), probe[:n]...)
			out.Body = io.NopCloser(bytes.NewReader(raw))
			out.ContentLength = int64(len(raw))
			out.TransferEncoding = nil
			out.Header.Set("Content-Length", strconv.Itoa(len(raw)))
			out.Header.Del(nodeproto.ModelRelayBodyEncodingHeader)
			_ = origBody.Close()
			return out, nil, nil
		}
		return nil, nil, err
	}

	// If known ContentLength fits within modelRelayGzipBufLimit, compress in-memory so we get an exact ContentLength
	// and can skip gzip if the payload is incompressible (e.g., already compressed binary/image data).
	if req.ContentLength >= modelRelayGzipMinBytes && req.ContentLength <= modelRelayGzipBufLimit {
		var compBuf bytes.Buffer
		gz, gerr := gzip.NewWriterLevel(&compBuf, gzip.BestSpeed)
		if gerr != nil {
			return nil, nil, gerr
		}
		var rawPrefix bytes.Buffer
		// Keep raw bytes only while we might still decide to send raw if incompressible; cap raw copy to ContentLength.
		rawPrefix.Grow(int(req.ContentLength))
		_, _ = rawPrefix.Write(probe[:n])
		if _, werr := gz.Write(probe[:n]); werr != nil {
			_ = gz.Close()
			return nil, nil, werr
		}
		if _, cerr := io.Copy(io.MultiWriter(gz, &rawPrefix), origBody); cerr != nil {
			_ = gz.Close()
			return nil, nil, cerr
		}
		if cerr := gz.Close(); cerr != nil {
			return nil, nil, cerr
		}
		_ = origBody.Close()

		out := req.Clone(req.Context())
		if compBuf.Len() < rawPrefix.Len() {
			compBytes := compBuf.Bytes()
			out.Body = io.NopCloser(bytes.NewReader(compBytes))
			out.GetBody = func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(compBytes)), nil
			}
			out.ContentLength = int64(len(compBytes))
			out.TransferEncoding = nil
			out.Header.Set("Content-Length", strconv.Itoa(len(compBytes)))
			out.Header.Set(nodeproto.ModelRelayBodyEncodingHeader, string(nodeproto.ModelRelayBodyEncodingGzip))
			return out, nil, nil
		}
		rawBytes := rawPrefix.Bytes()
		out.Body = io.NopCloser(bytes.NewReader(rawBytes))
		out.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(rawBytes)), nil
		}
		out.ContentLength = int64(len(rawBytes))
		out.TransferEncoding = nil
		out.Header.Set("Content-Length", strconv.Itoa(len(rawBytes)))
		out.Header.Del(nodeproto.ModelRelayBodyEncodingHeader)
		return out, nil, nil
	}

	// Streaming gzip for very large (> modelRelayGzipBufLimit) or unknown-length chunked request bodies.
	pr, pw := io.Pipe()
	ctx := req.Context()
	stopCancel := context.AfterFunc(ctx, func() {
		_ = pr.CloseWithError(ctx.Err())
		_ = pw.CloseWithError(ctx.Err())
		_ = origBody.Close()
	})
	go func() {
		defer stopCancel()
		defer origBody.Close()
		gz, gerr := gzip.NewWriterLevel(pw, gzip.BestSpeed)
		if gerr != nil {
			_ = pw.CloseWithError(gerr)
			return
		}
		if _, werr := gz.Write(probe[:n]); werr != nil {
			_ = gz.Close()
			_ = pw.CloseWithError(werr)
			return
		}
		if _, cerr := io.Copy(gz, origBody); cerr != nil {
			_ = gz.Close()
			_ = pw.CloseWithError(cerr)
			return
		}
		if cerr := gz.Close(); cerr != nil {
			_ = pw.CloseWithError(cerr)
			return
		}
		_ = pw.Close()
	}()

	out := req.Clone(req.Context())
	out.Body = pr
	out.ContentLength = -1
	out.Header.Del("Content-Length")
	out.Header.Set(nodeproto.ModelRelayBodyEncodingHeader, string(nodeproto.ModelRelayBodyEncodingGzip))
	cleanup := func() {
		stopCancel()
		_ = pr.Close()
	}
	return out, cleanup, nil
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

func dialModelRelayStreamOnConn(ctx context.Context, conn *ModelRelayConn, provider string) (net.Conn, error) {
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
		ID:                   nodeproto.ModelStreamID(id),
		Provider:             provider,
		StreamVersion:        nodeproto.ModelStreamVersion,
		RequestBodyEncodings: []nodeproto.ModelRelayBodyEncoding{nodeproto.ModelRelayBodyEncodingGzip},
	}, &reply)
	if err != nil {
		conn.mux.Abort(id, err)
		return nil, err
	}
	if reply.StreamVersion != nodeproto.ModelStreamVersion {
		conn.mux.Abort(id, errors.New("unsupported model relay stream version"))
		return nil, fmt.Errorf("model relay: unsupported stream version %d", reply.StreamVersion)
	}
	conn.recordNegotiatedBodyEncoding(reply.AcceptedBodyEncoding)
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
	release, admitted := p.enterRelayRequest()
	if !admitted {
		w.Header().Set("Retry-After", "2")
		http.Error(w, "model relay restarting", http.StatusServiceUnavailable)
		return
	}
	defer release()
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
