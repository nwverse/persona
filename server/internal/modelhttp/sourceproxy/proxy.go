// Package sourceproxy runs a loopback HTTP reverse proxy that attaches
// Persona's model-source attribution headers (X-Persona-*) for clients that
// cannot configure custom request headers directly (such as Antigravity CLI/ACP).
//
//persona:layer application
package sourceproxy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/osproc"
)

const (
	prefixPath        = "/p/"
	tokenBytes        = 20 // 40 lowercase hex characters (within 16-24 random bytes)
	maxRedirectDepth  = 10
	shutdownTimeout   = 2 * time.Second
	readHeaderTimeout = 30 * time.Second
)

var errCrossOriginRedirect = errors.New("sourceproxy: cross-origin redirect blocked")

type leaseKey struct {
	upstream string
	source   modelhttp.Source
	proxyKey string
}

type lease struct {
	token       string
	scope       string
	upstream    string
	upstreamURL *url.URL
	source      modelhttp.Source
	proxy       *httputil.ReverseProxy
	transport   *http.Transport
}

// Proxy is a fail-closed loopback reverse proxy multiplexing per-(upstream, source)
// attribution leases behind opaque random path prefixes on 127.0.0.1:0.
type Proxy struct {
	ln        net.Listener
	srv       *http.Server
	addr      string
	transport http.RoundTripper

	mu      sync.RWMutex
	closed  bool
	byKey   map[leaseKey]*lease
	byToken map[string]*lease
}

// New binds a loopback listener on 127.0.0.1:0 and starts serving leases.
func New() (*Proxy, error) {
	return NewWithTransport(nil)
}

// NewWithTransport binds 127.0.0.1:0 and uses rt for upstream requests when non-nil.
func NewWithTransport(rt http.RoundTripper) (*Proxy, error) {
	ln, err := osproc.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p := &Proxy{
		ln:        ln,
		addr:      ln.Addr().String(),
		transport: rt,
		byKey:     make(map[leaseKey]*lease),
		byToken:   make(map[string]*lease),
	}
	p.srv = &http.Server{
		Handler:           http.HandlerFunc(p.serveHTTP),
		ReadHeaderTimeout: readHeaderTimeout,
	}
	go func() {
		_ = p.srv.Serve(ln)
	}()
	return p, nil
}

// Addr returns the bound loopback host:port address.
func (p *Proxy) Addr() string {
	if p == nil {
		return ""
	}
	return p.addr
}

// Acquire returns a reusable loopback base URL and opaque worker scope for
// (upstream, source). It fails closed (ok == false) when upstream is not
// permitted by modelhttp.SourceAllowed or when source has no role.
func (p *Proxy) Acquire(upstream string, source modelhttp.Source) (proxyURL, scope string, ok bool) {
	return p.AcquireWithProxyEnv(upstream, source, nil)
}

// AcquireWithProxyEnv is Acquire with optional outbound proxy environment
// overrides (HTTP_PROXY/HTTPS_PROXY/ALL_PROXY/NO_PROXY) for dialing upstream.
func (p *Proxy) AcquireWithProxyEnv(upstream string, source modelhttp.Source, proxyEnv map[string]string) (proxyURL, scope string, ok bool) {
	if p == nil || source.Role == "" {
		return "", "", false
	}
	upstream = strings.TrimSpace(upstream)
	if !modelhttp.SourceAllowed(upstream) {
		return "", "", false
	}
	u, err := url.Parse(upstream)
	if err != nil || u.Opaque != "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", "", false
	}
	safe := source.Safe()
	cleanProxy := filterProxyEnv(proxyEnv)
	key := leaseKey{
		upstream: u.String(),
		source:   safe,
		proxyKey: canonicalEnvKey(cleanProxy),
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return "", "", false
	}
	if existing, exists := p.byKey[key]; exists {
		return p.leaseURL(existing.token), existing.scope, true
	}

	token, err := randomToken()
	if err != nil {
		return "", "", false
	}
	l := p.newLease(token, u, safe, cleanProxy)
	p.byKey[key] = l
	p.byToken[token] = l
	return p.leaseURL(token), l.scope, true
}

func (p *Proxy) leaseURL(token string) string {
	return "http://" + p.addr + prefixPath + token
}

func (p *Proxy) newLease(token string, target *url.URL, safe modelhttp.Source, proxyEnv map[string]string) *lease {
	targetCopy := *target
	upstreamOrigin := originOf(&targetCopy)
	upstreamStr := targetCopy.String()

	var ownedTransport *http.Transport
	rt := p.transport
	if rt == nil {
		base, ok := http.DefaultTransport.(*http.Transport)
		if ok {
			ownedTransport = base.Clone()
		} else {
			ownedTransport = &http.Transport{}
		}
		if len(proxyEnv) > 0 {
			ownedTransport.Proxy = proxyFuncFromMap(proxyEnv)
		}
		rt = ownedTransport
	}

	prefix := prefixPath + token
	basePath := strings.TrimRight(targetCopy.Path, "/")
	rp := &httputil.ReverseProxy{
		FlushInterval: -1,
		Transport:     rt,
		Rewrite: func(pr *httputil.ProxyRequest) {
			inPath := pr.In.URL.Path
			rest := strings.TrimPrefix(inPath, prefix)
			if rest != "" && !strings.HasPrefix(rest, "/") {
				rest = "/" + rest
			}
			outPath := basePath + rest
			if outPath == "" {
				outPath = "/"
			}
			pr.Out.URL.Scheme = targetCopy.Scheme
			pr.Out.URL.Host = targetCopy.Host
			pr.Out.URL.Path = outPath
			if pr.In.URL.RawPath != "" && strings.HasPrefix(pr.In.URL.RawPath, prefix) {
				rawRest := strings.TrimPrefix(pr.In.URL.RawPath, prefix)
				if rawRest != "" && !strings.HasPrefix(rawRest, "/") {
					rawRest = "/" + rawRest
				}
				pr.Out.URL.RawPath = basePath + rawRest
			} else {
				pr.Out.URL.RawPath = ""
			}
			pr.Out.URL.RawQuery = mergeQuery(targetCopy.RawQuery, pr.In.URL.RawQuery)
			pr.Out.Host = targetCopy.Host
			modelhttp.ClearSource(pr.Out.Header)
			safe.ApplyForURL(pr.Out.Header, upstreamStr)
		},
		ModifyResponse: func(resp *http.Response) error {
			if resp.StatusCode >= 300 && resp.StatusCode < 400 {
				loc := strings.TrimSpace(resp.Header.Get("Location"))
				if loc != "" {
					resolved, err := resp.Request.URL.Parse(loc)
					if err != nil || originOf(resolved) != upstreamOrigin || resolved.User != nil {
						modelhttp.ClearSource(resp.Header)
						modelhttp.ClearSource(resp.Request.Header)
						return errCrossOriginRedirect
					}
				}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			if errors.Is(err, errCrossOriginRedirect) {
				http.Error(w, "cross-origin redirect blocked", http.StatusBadGateway)
				return
			}
			http.Error(w, "upstream unavailable", http.StatusBadGateway)
		},
	}

	return &lease{
		token:       token,
		scope:       "src:" + token[:16],
		upstream:    upstreamStr,
		upstreamURL: &targetCopy,
		source:      safe,
		proxy:       rp,
		transport:   ownedTransport,
	}
}

func (p *Proxy) serveHTTP(w http.ResponseWriter, r *http.Request) {
	rest, ok := strings.CutPrefix(r.URL.Path, prefixPath)
	if !ok || rest == "" {
		http.NotFound(w, r)
		return
	}
	token := rest
	if slash := strings.IndexByte(rest, '/'); slash >= 0 {
		token = rest[:slash]
	}
	p.mu.RLock()
	l := p.byToken[token]
	closed := p.closed
	p.mu.RUnlock()
	if closed || l == nil {
		http.NotFound(w, r)
		return
	}
	l.proxy.ServeHTTP(w, r)
}

// Close shuts down the loopback server and releases all lease transports.
func (p *Proxy) Close() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	transports := make([]*http.Transport, 0, len(p.byToken))
	for _, l := range p.byToken {
		if l.transport != nil {
			transports = append(transports, l.transport)
		}
	}
	p.byKey = nil
	p.byToken = nil
	p.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	err := p.srv.Shutdown(ctx)
	if err != nil {
		_ = p.srv.Close()
	}
	for _, tr := range transports {
		tr.CloseIdleConnections()
	}
	return err
}

// CheckRedirect returns an http.Client CheckRedirect hook that strips
// X-Persona-* attribution headers on redirect and blocks cross-origin redirects
// away from upstream.
func CheckRedirect(upstream string) func(req *http.Request, via []*http.Request) error {
	base, err := url.Parse(strings.TrimSpace(upstream))
	wantOrigin := ""
	if err == nil {
		wantOrigin = originOf(base)
	}
	return func(req *http.Request, via []*http.Request) error {
		modelhttp.ClearSource(req.Header)
		if wantOrigin == "" || req.URL == nil || req.URL.User != nil || originOf(req.URL) != wantOrigin {
			return errCrossOriginRedirect
		}
		if len(via) >= maxRedirectDepth {
			return errors.New("sourceproxy: stopped after too many redirects")
		}
		return nil
	}
}

// MergeNoProxy ensures 127.0.0.1, localhost, and ::1 appear in a comma-separated
// NO_PROXY list without duplicating existing entries.
func MergeNoProxy(existing string) string {
	var parts []string
	hasLoopbackIP, hasLocalhost, hasIPv6Loopback := false, false, false
	for _, raw := range strings.Split(existing, ",") {
		item := strings.TrimSpace(raw)
		if item == "" {
			continue
		}
		parts = append(parts, item)
		switch {
		case strings.EqualFold(item, "127.0.0.1"):
			hasLoopbackIP = true
		case strings.EqualFold(item, "localhost"):
			hasLocalhost = true
		case item == "::1":
			hasIPv6Loopback = true
		}
	}
	if !hasLoopbackIP {
		parts = append(parts, "127.0.0.1")
	}
	if !hasLocalhost {
		parts = append(parts, "localhost")
	}
	if !hasIPv6Loopback {
		parts = append(parts, "::1")
	}
	return strings.Join(parts, ",")
}

// ApplyNoProxyEnv merges 127.0.0.1 and localhost into both NO_PROXY and
// no_proxy in a KEY=VALUE environment slice.
func ApplyNoProxyEnv(env []string) []string {
	upper := MergeNoProxy(lastEnvValue(env, "NO_PROXY"))
	lower := MergeNoProxy(lastEnvValue(env, "no_proxy"))
	out := make([]string, 0, len(env)+2)
	for _, kv := range env {
		k, _, ok := strings.Cut(kv, "=")
		if ok && (k == "NO_PROXY" || k == "no_proxy") {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "NO_PROXY="+upper, "no_proxy="+lower)
}

// ApplyNoProxyMap merges 127.0.0.1 and localhost into both NO_PROXY and
// no_proxy in env.
func ApplyNoProxyMap(env map[string]string) {
	if env == nil {
		return
	}
	env["NO_PROXY"] = MergeNoProxy(env["NO_PROXY"])
	env["no_proxy"] = MergeNoProxy(env["no_proxy"])
}

// ApplyEnv rewrites GOOGLE_GEMINI_BASE_URL in env to a loopback lease on p when
// allowed by modelhttp.SourceAllowed, and merges loopback bypasses into
// NO_PROXY/no_proxy. When not allowed, env is returned untouched.
func ApplyEnv(p *Proxy, env []string, source modelhttp.Source) (out []string, scope string, applied bool) {
	upstream := strings.TrimSpace(lastEnvValue(env, "GOOGLE_GEMINI_BASE_URL"))
	if p == nil || upstream == "" || source.Role == "" || !modelhttp.SourceAllowed(upstream) {
		return env, "", false
	}
	proxyURL, leaseScope, ok := p.AcquireWithProxyEnv(upstream, source, proxyEnvFromSlice(env))
	if !ok {
		return env, "", false
	}
	replaced := make([]string, 0, len(env)+3)
	for _, kv := range env {
		k, _, hasEq := strings.Cut(kv, "=")
		if hasEq && k == "GOOGLE_GEMINI_BASE_URL" {
			continue
		}
		replaced = append(replaced, kv)
	}
	replaced = append(replaced, "GOOGLE_GEMINI_BASE_URL="+proxyURL)
	return ApplyNoProxyEnv(replaced), leaseScope, true
}

// ApplyMap clones env and rewrites GOOGLE_GEMINI_BASE_URL to a loopback lease
// on p when allowed by modelhttp.SourceAllowed, merging loopback bypasses into
// NO_PROXY/no_proxy. When not allowed, env is returned untouched.
func ApplyMap(p *Proxy, env map[string]string, source modelhttp.Source) (out map[string]string, scope string, applied bool) {
	if p == nil || len(env) == 0 || source.Role == "" {
		return env, "", false
	}
	upstream := strings.TrimSpace(env["GOOGLE_GEMINI_BASE_URL"])
	if upstream == "" || !modelhttp.SourceAllowed(upstream) {
		return env, "", false
	}
	proxyURL, leaseScope, ok := p.AcquireWithProxyEnv(upstream, source, env)
	if !ok {
		return env, "", false
	}
	cloned := maps.Clone(env)
	cloned["GOOGLE_GEMINI_BASE_URL"] = proxyURL
	ApplyNoProxyMap(cloned)
	return cloned, leaseScope, true
}

func randomToken() (string, error) {
	buf := make([]byte, tokenBytes)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func originOf(u *url.URL) string {
	if u == nil {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" || (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		return scheme + "://" + host
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}

func mergeQuery(baseQ, reqQ string) string {
	switch {
	case baseQ == "":
		return reqQ
	case reqQ == "":
		return baseQ
	default:
		return baseQ + "&" + reqQ
	}
}

func lastEnvValue(env []string, key string) string {
	val := ""
	prefix := key + "="
	for _, kv := range env {
		if rest, ok := strings.CutPrefix(kv, prefix); ok {
			val = rest
		}
	}
	return val
}

var proxyEnvKeys = []string{
	"HTTP_PROXY", "http_proxy",
	"HTTPS_PROXY", "https_proxy",
	"ALL_PROXY", "all_proxy",
	"NO_PROXY", "no_proxy",
}

func filterProxyEnv(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	var out map[string]string
	for _, k := range proxyEnvKeys {
		if v := strings.TrimSpace(in[k]); v != "" {
			if out == nil {
				out = make(map[string]string, 4)
			}
			out[k] = v
		}
	}
	return out
}

func proxyEnvFromSlice(env []string) map[string]string {
	var out map[string]string
	for _, k := range proxyEnvKeys {
		if v := strings.TrimSpace(lastEnvValue(env, k)); v != "" {
			if out == nil {
				out = make(map[string]string, 4)
			}
			out[k] = v
		}
	}
	return out
}

func canonicalEnvKey(m map[string]string) string {
	if len(m) == 0 {
		return ""
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(m[k])
		b.WriteByte(0)
	}
	return b.String()
}

func proxyFuncFromMap(env map[string]string) func(*http.Request) (*url.URL, error) {
	pick := func(upper, lower string) string {
		if v := env[upper]; v != "" {
			return v
		}
		return env[lower]
	}
	noProxy := pick("NO_PROXY", "no_proxy")
	httpProxy := pick("HTTP_PROXY", "http_proxy")
	httpsProxy := pick("HTTPS_PROXY", "https_proxy")
	allProxy := pick("ALL_PROXY", "all_proxy")
	return func(req *http.Request) (*url.URL, error) {
		if req == nil || req.URL == nil {
			return nil, nil
		}
		if hostMatchesNoProxy(req.URL.Hostname(), noProxy) {
			return nil, nil
		}
		raw := ""
		switch strings.ToLower(req.URL.Scheme) {
		case "https":
			raw = httpsProxy
		case "http":
			raw = httpProxy
		}
		if raw == "" {
			raw = allProxy
		}
		if raw == "" {
			return nil, nil
		}
		if !strings.Contains(raw, "://") {
			raw = "http://" + raw
		}
		return url.Parse(raw)
	}
}

func hostMatchesNoProxy(host, noProxy string) bool {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if host == "" || strings.TrimSpace(noProxy) == "" {
		return false
	}
	for _, raw := range strings.Split(noProxy, ",") {
		entry := strings.ToLower(strings.TrimSpace(raw))
		if entry == "" {
			continue
		}
		if entry == "*" {
			return true
		}
		if h, _, err := net.SplitHostPort(entry); err == nil {
			entry = h
		}
		entry = strings.TrimSuffix(entry, ".")
		if strings.HasPrefix(entry, ".") {
			if host == entry[1:] || strings.HasSuffix(host, entry) {
				return true
			}
			continue
		}
		if host == entry || strings.HasSuffix(host, "."+entry) {
			return true
		}
	}
	return false
}
