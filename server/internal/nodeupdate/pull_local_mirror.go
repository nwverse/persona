package nodeupdate

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// EnvNodeUpdateLocalBase configures a node-local opt-in artifact mirror base URL
	// (e.g. an in-cluster or VPC HTTP/HTTPS service). Only the node's own process
	// environment authorizes this origin; the Hub never supplies private URLs.
	EnvNodeUpdateLocalBase = "PERSONA_NODE_UPDATE_LOCAL_BASE"

	maxLocalMirrorRedirects = 5
	maxLocalMirrorSegLen    = 64
)

var (
	// Short timeouts keep local-mirror misses or unreachable cluster services from
	// delaying the transparent fallback to Hub gzip RPC transfer.
	localMirrorDialTimeout   = 5 * time.Second
	localMirrorHeaderTimeout = 10 * time.Second
	localMirrorIdleTimeout   = 30 * time.Second
	localMirrorMaxTimeout    = 2 * time.Minute

	// Test seam overridden only by unit tests in this package.
	localMirrorHTTPClient = newLocalMirrorHTTPClient
)

// ParseLocalMirrorBase validates a node-local artifact mirror base URL.
// It allows only http:// or https:// URLs with a non-empty host, no userinfo
// credentials, and no query or fragment, returning a normalized URL without any
// trailing slash on its path.
func ParseLocalMirrorBase(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("local mirror base URL is empty")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid local mirror base URL: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, errors.New("local mirror base URL must use http or https")
	}
	if u.User != nil {
		return nil, errors.New("local mirror base URL must not contain credentials")
	}
	if strings.TrimSpace(u.Hostname()) == "" {
		return nil, errors.New("local mirror base URL has no host")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return nil, errors.New("local mirror base URL must not contain query or fragment")
	}
	if u.Opaque != "" {
		return nil, errors.New("local mirror base URL must not be opaque")
	}
	u.Scheme = scheme
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return u, nil
}

// LocalMirrorEnabled reports whether PERSONA_NODE_UPDATE_LOCAL_BASE is configured
// with a valid node-local artifact mirror base URL.
func LocalMirrorEnabled() bool {
	_, err := ParseLocalMirrorBase(os.Getenv(EnvNodeUpdateLocalBase))
	return err == nil
}

func localMirrorOrigin(u *url.URL) (scheme, host string) {
	scheme = strings.ToLower(u.Scheme)
	h := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		if scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return scheme, net.JoinHostPort(h, port)
}

func sameLocalMirrorOrigin(base, target *url.URL) bool {
	if base == nil || target == nil {
		return false
	}
	bs, bh := localMirrorOrigin(base)
	ts, th := localMirrorOrigin(target)
	return bs == ts && bh == th
}

func isHexCommit40(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) != 40 {
		return "", false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return "", false
		}
	}
	return s, true
}

// safeLocalMirrorSegment validates a single path token (Program, OS, Arch):
// non-empty ASCII alphanumeric with internal hyphens/underscores/dots allowed,
// never "." / ".." / leading dot / slashes / whitespace.
func safeLocalMirrorSegment(s string) bool {
	if len(s) == 0 || len(s) > maxLocalMirrorSegLen {
		return false
	}
	if s == "." || s == ".." || strings.Contains(s, "..") {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if i == 0 {
			if !isAlnum {
				return false
			}
			continue
		}
		if !isAlnum && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

func localMirrorCandidateURL(base *url.URL, relPath string) *url.URL {
	u := *base
	u.Path = strings.TrimRight(base.Path, "/") + "/" + strings.TrimLeft(relPath, "/")
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return &u
}

func localMirrorCandidates(base *url.URL, binSHA, commit, program, goos, goarch string) []*url.URL {
	urls := []*url.URL{
		localMirrorCandidateURL(base, "by-sha256/"+binSHA+".gz"),
		localMirrorCandidateURL(base, "by-sha256/"+binSHA),
	}
	if commit != "" && program != "" && goos != "" && goarch != "" {
		name := program + "-" + goos + "-" + goarch
		if goos == "windows" {
			name += ".exe"
		}
		urls = append(urls,
			localMirrorCandidateURL(base, commit+"/bin/"+name+".gz"),
			localMirrorCandidateURL(base, commit+"/bin/"+name),
		)
	}
	return urls
}

func checkLocalMirrorRedirect(base *url.URL) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxLocalMirrorRedirects {
			return fmt.Errorf("local mirror stopped after %d redirects", maxLocalMirrorRedirects)
		}
		if req.URL == nil {
			return errors.New("local mirror redirect missing URL")
		}
		if req.URL.User != nil {
			return errors.New("local mirror redirect must not contain credentials")
		}
		if !sameLocalMirrorOrigin(base, req.URL) {
			return fmt.Errorf("local mirror redirect rejected: cross-origin target %s://%s", req.URL.Scheme, req.URL.Host)
		}
		req.Header.Set("Accept-Encoding", "identity")
		return nil
	}
}

func newLocalMirrorHTTPClient(base *url.URL, idle time.Duration) *http.Client {
	dialTimeout := localMirrorDialTimeout
	if dialTimeout <= 0 {
		dialTimeout = 5 * time.Second
	}
	headerTimeout := localMirrorHeaderTimeout
	if headerTimeout <= 0 {
		headerTimeout = 10 * time.Second
	}
	dialer := &net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		// Explicitly bypass environment proxies so cluster/VPC Service requests never
		// route through an outbound internet proxy.
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   headerTimeout,
		ResponseHeaderTimeout: headerTimeout,
		IdleConnTimeout:       30 * time.Second,
	}
	return &http.Client{
		Timeout:       0,
		CheckRedirect: checkLocalMirrorRedirect(base),
		Transport: &pullRoundTripper{
			idle:       idle,
			direct:     tr,
			dialer:     dialer,
			forceRoute: pullRouteDirect,
		},
	}
}

func (m *Manager) pullLocalMirror(ctx context.Context, version string, p proto.NodeUpdatePullParams) (proto.NodeUpdatePullResult, error) {
	base, err := ParseLocalMirrorBase(os.Getenv(EnvNodeUpdateLocalBase))
	if err != nil {
		return proto.NodeUpdatePullResult{}, fmt.Errorf("node local mirror pull disabled: %w", err)
	}
	if p.BinarySize <= 0 {
		return proto.NodeUpdatePullResult{}, errors.New("invalid node update local mirror pull binary_size: size must be greater than zero")
	}
	if p.BinarySize > MaxSize {
		return proto.NodeUpdatePullResult{}, fmt.Errorf("invalid node update local mirror pull binary_size: %d bytes exceeds maximum %d bytes", p.BinarySize, MaxSize)
	}
	binSHA, okBin := normalizePullSHA256(p.BinarySHA256)
	if !okBin {
		return proto.NodeUpdatePullResult{}, errors.New("invalid node update local mirror pull binary_sha256")
	}

	program := strings.TrimSpace(p.Program)
	goos := strings.TrimSpace(p.OS)
	goarch := strings.TrimSpace(p.Arch)
	for _, field := range []struct {
		name, val string
	}{
		{"program", program},
		{"os", goos},
		{"arch", goarch},
	} {
		if field.val != "" && !safeLocalMirrorSegment(field.val) {
			return proto.NodeUpdatePullResult{}, fmt.Errorf("invalid node update local mirror pull %s: %q", field.name, field.val)
		}
	}
	var commit string
	if rawCommit := strings.TrimSpace(p.Commit); rawCommit != "" {
		var okCommit bool
		commit, okCommit = isHexCommit40(rawCommit)
		if !okCommit {
			return proto.NodeUpdatePullResult{}, fmt.Errorf("invalid node update local mirror pull commit: %q", rawCommit)
		}
	}
	candidates := localMirrorCandidates(base, binSHA, commit, program, goos, goarch)

	m.mu.Lock()
	if err := m.available(); err != nil {
		m.mu.Unlock()
		return proto.NodeUpdatePullResult{}, err
	}
	m.expireLocked()
	if m.upload != nil || m.pulling {
		m.mu.Unlock()
		return proto.NodeUpdatePullResult{}, errors.New("another node update is in progress")
	}
	if version == m.version {
		m.mu.Unlock()
		return proto.NodeUpdatePullResult{}, errors.New(AlreadyRunsTargetMessage)
	}
	if err := checkPendingSwap(m.exe); err != nil {
		m.mu.Unlock()
		return proto.NodeUpdatePullResult{}, err
	}
	m.pulling = true
	exeDir := filepath.Dir(m.exe)
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.pulling = false
		m.mu.Unlock()
	}()

	budget := localMirrorMaxTimeout
	if budget <= 0 {
		budget = 2 * time.Minute
	}
	pullCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()

	client := localMirrorHTTPClient(base, localMirrorIdleTimeout)

	var (
		stagedPath string
		wireBytes  int64
		usedURL    *url.URL
		lastErr    error
	)
	for _, cand := range candidates {
		if pullCtx.Err() != nil {
			lastErr = pullCtx.Err()
			break
		}
		path, downloaded, err := downloadLocalMirrorCandidate(pullCtx, client, cand, exeDir, p.BinarySize, binSHA)
		if err == nil {
			stagedPath = path
			wireBytes = downloaded
			usedURL = cand
			lastErr = nil
			break
		}
		lastErr = err
		if m.logf != nil {
			m.logf("node update local mirror: candidate %s failed: %v", cand.Path, err)
		}
	}
	if lastErr != nil {
		if ctxErr := pullCtx.Err(); ctxErr != nil {
			return proto.NodeUpdatePullResult{}, ctxErr
		}
		return proto.NodeUpdatePullResult{}, lastErr
	}

	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(stagedPath)
		}
	}()
	if err := ctx.Err(); err != nil {
		return proto.NodeUpdatePullResult{}, err
	}
	if m.logf != nil && usedURL != nil {
		m.logf("node update: pulled %s from local mirror %s (%d -> %d bytes)", version, usedURL.Path, wireBytes, p.BinarySize)
	}
	res, err := m.registerPulledUpload(version, stagedPath, p.BinarySize, binSHA)
	if err != nil {
		return proto.NodeUpdatePullResult{}, err
	}
	ok = true
	return res, nil
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func downloadLocalMirrorCandidate(
	ctx context.Context,
	client *http.Client,
	u *url.URL,
	dir string,
	wantSize int64,
	wantBinarySHA string,
) (string, int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := client.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", 0, fmt.Errorf("local mirror download: HTTP %d", resp.StatusCode)
	}

	out, err := os.CreateTemp(dir, ".node-update-stage-*"+exeSuffix)
	if err != nil {
		return "", 0, err
	}
	stagedPath := out.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(stagedPath)
		}
	}()

	isGzip := strings.HasSuffix(strings.ToLower(u.Path), ".gz")
	// Bound raw wire bytes read from the mirror even when gzip-encoded so a malicious or
	// corrupt response cannot exhaust network/CPU before hitting the unpacked limit.
	wireLimit := io.LimitReader(resp.Body, MaxSize+1)
	counted := &countingReader{r: wireLimit}

	var src io.Reader = counted
	var zr *gzip.Reader
	if isGzip {
		zr, err = gzip.NewReader(counted)
		if err != nil {
			_ = out.Close()
			return "", 0, fmt.Errorf("local mirror gzip header: %w", err)
		}
		defer zr.Close()
		src = zr
	}

	h := sha256.New()
	// Cap unpacked bytes to min(wantSize, MaxSize)+1 so oversized payloads stop immediately.
	unpackedLimit := min(wantSize, int64(MaxSize)) + 1
	n, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(src, unpackedLimit))
	closeOutErr := out.Close()
	if copyErr != nil {
		if isGzip {
			return "", 0, fmt.Errorf("local mirror decompress: %w", copyErr)
		}
		return "", 0, fmt.Errorf("local mirror copy: %w", copyErr)
	}
	if closeOutErr != nil {
		return "", 0, closeOutErr
	}
	if n != wantSize {
		return "", 0, fmt.Errorf("local mirror binary size mismatch: got %d, want %d", n, wantSize)
	}
	if isGzip {
		if err := zr.Close(); err != nil {
			return "", 0, fmt.Errorf("local mirror gzip trailer: %w", err)
		}
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != wantBinarySHA {
		return "", 0, errors.New("local mirror executable binary_sha256 mismatch")
	}
	if err := os.Chmod(stagedPath, 0o755); err != nil {
		return "", 0, err
	}
	ok = true
	return stagedPath, counted.n, nil
}
