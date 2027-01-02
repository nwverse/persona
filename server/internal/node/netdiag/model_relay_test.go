package netdiag

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/streams"
)

// bindFakeModelRelayManager wires proxy to an in-memory manager peer/mux that relays every dialed provider stream
// to upstream. Returning disconnect detaches and closes the simulated manager link.
func bindFakeModelRelayManager(t *testing.T, proxy *ModelRelayProxy, upstream *httptest.Server, announce bool) (disconnect func(), dialedProviders *sync.Map) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	n2mR, n2mW := io.Pipe()
	m2nR, m2nW := io.Pipe()

	nodePeer := rpc.New("node", n2mW)
	nodeMux := streams.New(nodePeer.Notify)
	mgrPeer := rpc.New("mgr", m2nW)
	mgrMux := streams.New(mgrPeer.Notify)
	dialed := &sync.Map{}

	mgrPeer.OnRequest = func(rctx context.Context, method string, params json.RawMessage) (any, error) {
		if method != nodeproto.MethodModelRelayDial {
			return nil, &rpc.Error{Code: "unknown", Message: method}
		}
		var req nodeproto.ModelRelayDial
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &rpc.Error{Code: "bad_request", Message: err.Error()}
		}
		dialed.Store(req.Provider, true)
		u := upstream.Listener.Addr().String()
		rawConn, err := net.DialTimeout("tcp", u, 2*time.Second)
		if err != nil {
			return nil, &rpc.Error{Code: "failed", Message: err.Error()}
		}
		tc := rawConn.(*net.TCPConn)
		if err := mgrMux.Open(string(req.ID)); err != nil {
			_ = tc.Close()
			return nil, &rpc.Error{Code: "failed", Message: err.Error()}
		}
		mgrMux.StartHalfClose(string(req.ID), tc, false)
		return nodeproto.ModelRelayDialReply{StreamVersion: nodeproto.ModelStreamVersion}, nil
	}
	mgrPeer.OnEvent = func(ev string, p json.RawMessage) { mgrMux.Event(ev, p) }
	nodePeer.OnEvent = func(ev string, p json.RawMessage) { nodeMux.Event(ev, p) }

	go func() { _ = nodePeer.Serve(ctx, m2nR) }()
	go func() { _ = mgrPeer.Serve(ctx, n2mR) }()

	conn := NewModelRelayConn(nodeMux, nodePeer, func() bool { return announce })
	proxy.Bind(conn)

	stop := func() {
		proxy.Unbind(conn)
		cancel()
		nodeMux.CloseAll()
		mgrMux.CloseAll()
		_ = n2mW.Close()
		_ = m2nW.Close()
		_ = n2mR.Close()
		_ = m2nR.Close()
	}
	t.Cleanup(stop)
	return stop, dialed
}

// TestModelRelayLazyStartNoStateFile verifies that a node that never receives a RelayViaHub provider neither binds a
// loopback socket nor creates model-relay.json.
func TestModelRelayLazyStartNoStateFile(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "run", ModelRelayStateFile)
	p := NewModelRelayProxyWithState(statePath, nil)
	defer p.Close()

	if addr := p.Addr(); addr != "" {
		t.Fatalf("unused proxy bound %q, want empty", addr)
	}
	if _, err := os.Stat(statePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unused proxy created state file (stat err = %v), want ErrNotExist", err)
	}
}

// TestModelRelayPersistsAndRestoresBeforeRouteURL verifies the core #53041 fix:
//   - Port and per-provider /mr/<token> routes are persisted atomically with mode 0600 and zero secrets.
//   - After Close() and recreation from the same statePath (simulating persona-node hot-upgrade / restart), the new
//     proxy eagerly rebinds the exact same 127.0.0.1:<port> and restores routes WITHOUT waiting for RouteURL().
//   - An existing client holding the old URL succeeds immediately once the manager link reconnects, and fails closed
//     with 503 while unbound.
func TestModelRelayPersistsAndRestoresBeforeRouteURL(t *testing.T) {
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"hit":%d,"path":%q}`, n, r.URL.Path)
	}))
	defer upstream.Close()

	statePath := filepath.Join(t.TempDir(), "run", ModelRelayStateFile)

	// Generation 1: allocate routes for two providers, verify 0600 file and no credentials.
	p1 := NewModelRelayProxyWithState(statePath, nil)
	stop1, _ := bindFakeModelRelayManager(t, p1, upstream, true)

	claudeURL := p1.RouteURL("claude_gw")
	codexURL := p1.RouteURL("codex_gw")
	if !strings.HasPrefix(claudeURL, "http://127.0.0.1:") || !strings.Contains(claudeURL, "/mr/") {
		t.Fatalf("unexpected claudeURL = %q", claudeURL)
	}
	if !strings.HasPrefix(codexURL, "http://127.0.0.1:") || codexURL == claudeURL {
		t.Fatalf("unexpected codexURL = %q", codexURL)
	}
	origAddr := p1.Addr()

	// Verify state file permissions (0600 on Unix), schema, and absence of credentials.
	info, err := os.Lstat(statePath)
	if err != nil {
		t.Fatalf("stat %s: %v", statePath, err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("state file is not regular: %v", info.Mode())
	}
	if runtime.GOOS != "windows" {
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("model-relay.json mode = %o, want 0600", perm)
		}
	}
	rawState, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read %s: %v", statePath, err)
	}
	var disk map[string]any
	if err := json.Unmarshal(rawState, &disk); err != nil {
		t.Fatalf("unmarshal state: %v", err)
	}
	if len(disk) != 2 || disk["port"] == nil || disk["routes"] == nil {
		t.Fatalf("state file must contain only port and routes (no credentials), got %s", rawState)
	}

	client := &http.Client{Timeout: 5 * time.Second}
	call := func(u string) (int, string, error) {
		resp, err := client.Get(u)
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), nil
	}

	if code, body, err := call(claudeURL + "/v1/messages"); err != nil || code != http.StatusOK || !strings.Contains(body, `"hit":1`) {
		t.Fatalf("gen1 claude call: code=%d body=%q err=%v", code, body, err)
	}

	// Simulate persona-node hot-upgrade / restart: close generation 1 cleanly before generation 2 starts.
	stop1()
	if err := p1.Close(); err != nil {
		t.Fatalf("p1.Close: %v", err)
	}

	// Generation 2: construct with the same statePath. Do NOT call RouteURL yet!
	p2 := NewModelRelayProxyWithState(statePath, nil)
	defer p2.Close()

	if gotAddr := p2.Addr(); gotAddr != origAddr {
		t.Fatalf("restarted proxy addr = %q, want %q (port drifted)", gotAddr, origAddr)
	}

	// Before manager link binds, requests to the old URL must fail closed with 503 (never ECONNREFUSED, never 200).
	if code, _, err := call(claudeURL + "/v1/messages"); err != nil || code != http.StatusServiceUnavailable {
		t.Fatalf("unbound restarted proxy call: code=%d err=%v, want 503", code, err)
	}

	// Unknown token must still return 404.
	if code, _, err := call("http://" + origAddr + "/mr/" + strings.Repeat("a", 40) + "/v1/messages"); err != nil || code != http.StatusNotFound {
		t.Fatalf("unknown token call: code=%d err=%v, want 404", code, err)
	}

	// Bind manager connection (still WITHOUT calling RouteURL!) and hit both original URLs directly.
	_, dialed := bindFakeModelRelayManager(t, p2, upstream, true)

	if code, body, err := call(claudeURL + "/v1/messages"); err != nil || code != http.StatusOK || !strings.Contains(body, `"hit":2`) {
		t.Fatalf("gen2 claude call before RouteURL: code=%d body=%q err=%v", code, body, err)
	}
	if code, body, err := call(codexURL + "/v1/responses"); err != nil || code != http.StatusOK || !strings.Contains(body, `"hit":3`) {
		t.Fatalf("gen2 codex call before RouteURL: code=%d body=%q err=%v", code, body, err)
	}
	if _, ok := dialed.Load("claude_gw"); !ok {
		t.Fatal("claude_gw provider was not dialed on gen2")
	}
	if _, ok := dialed.Load("codex_gw"); !ok {
		t.Fatal("codex_gw provider was not dialed on gen2")
	}

	// Subsequent RouteURL calls return the exact same URLs, and adding a new provider preserves old ones.
	if got := p2.RouteURL("claude_gw"); got != claudeURL {
		t.Fatalf("gen2 RouteURL(claude_gw) = %q, want %q", got, claudeURL)
	}
	if got := p2.RouteURL("codex_gw"); got != codexURL {
		t.Fatalf("gen2 RouteURL(codex_gw) = %q, want %q", got, codexURL)
	}
	geminiURL := p2.RouteURL("gemini_gw")
	if !strings.HasPrefix(geminiURL, "http://"+origAddr+"/mr/") || geminiURL == claudeURL || geminiURL == codexURL {
		t.Fatalf("gen2 new provider URL = %q, want prefix http://%s/mr/", geminiURL, origAddr)
	}
	if err := p2.Close(); err != nil {
		t.Fatalf("p2.Close: %v", err)
	}

	// Generation 3 sees all three providers persisted on the same port.
	p3 := NewModelRelayProxyWithState(statePath, nil)
	defer p3.Close()
	if got := p3.RouteURL("gemini_gw"); got != geminiURL {
		t.Fatalf("gen3 RouteURL(gemini_gw) = %q, want %q", got, geminiURL)
	}
	if got := p3.RouteURL("claude_gw"); got != claudeURL {
		t.Fatalf("gen3 RouteURL(claude_gw) = %q, want %q", got, claudeURL)
	}
}

// TestModelRelayPortConflictFallsBackAndUpdatesState verifies that if the persisted 127.0.0.1:<port> is already held
// by another process at startup, ModelRelayProxy smoothly falls back to 127.0.0.1:0, preserves all provider tokens,
// and persists the newly bound port to model-relay.json.
func TestModelRelayPortConflictFallsBackAndUpdatesState(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "run", ModelRelayStateFile)

	p1 := NewModelRelayProxyWithState(statePath, nil)
	u1 := p1.RouteURL("claude_gw")
	origAddr := p1.Addr()
	origToken := strings.TrimPrefix(u1, "http://"+origAddr+"/mr/")
	if err := p1.Close(); err != nil {
		t.Fatalf("p1.Close: %v", err)
	}

	// Occupy the saved port with an unrelated loopback listener.
	blocker, err := osproc.Listen("tcp", origAddr)
	if err != nil {
		t.Fatalf("occupy %s: %v", origAddr, err)
	}
	defer blocker.Close()

	p2 := NewModelRelayProxyWithState(statePath, nil)
	defer p2.Close()

	newAddr := p2.Addr()
	if newAddr == "" || newAddr == origAddr {
		t.Fatalf("fallback addr = %q, want a different non-empty 127.0.0.1 port than %q", newAddr, origAddr)
	}
	if !strings.HasPrefix(newAddr, "127.0.0.1:") {
		t.Fatalf("fallback addr = %q, want 127.0.0.1:<port>", newAddr)
	}
	u2 := p2.RouteURL("claude_gw")
	wantU2 := "http://" + newAddr + "/mr/" + origToken
	if u2 != wantU2 {
		t.Fatalf("token was not preserved across port fallback: got %q, want %q", u2, wantU2)
	}

	// Persisted file must now record the fallback port so the next restart stabilizes on it.
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read updated state: %v", err)
	}
	var disk modelRelayDiskState
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatalf("unmarshal updated state: %v", err)
	}
	_, portStr, _ := net.SplitHostPort(newAddr)
	if fmt.Sprintf("%d", disk.Port) != portStr {
		t.Fatalf("persisted port = %d, want %s", disk.Port, portStr)
	}
	if disk.Routes["claude_gw"] != origToken {
		t.Fatalf("persisted token = %q, want %q", disk.Routes["claude_gw"], origToken)
	}
}

// TestModelRelayStateValidationAndSymlinkRejected verifies security boundaries when loading model-relay.json:
//   - symlinks are ignored on load and never overwritten through symlink target;
//   - corrupt JSON, invalid ports, and malformed/short/non-hex tokens are safely ignored without binding or panicking;
//   - empty statePath stays strictly in memory.
func TestModelRelayStateValidationAndSymlinkRejected(t *testing.T) {
	t.Run("corrupt_and_invalid_tokens", func(t *testing.T) {
		dir := t.TempDir()
		badJSON := filepath.Join(dir, "bad.json")
		if err := os.WriteFile(badJSON, []byte("{not-json"), 0o600); err != nil {
			t.Fatal(err)
		}
		pBad := NewModelRelayProxyWithState(badJSON, nil)
		defer pBad.Close()
		if pBad.Addr() != "" {
			t.Fatalf("corrupt state file must stay lazy, got addr %q", pBad.Addr())
		}

		badTokens := filepath.Join(dir, "bad-tokens.json")
		payload := `{"port":99999,"routes":{"short":"abcd","upper":"` + strings.Repeat("A", 40) + `","slash":"../etc/passwd","empty":""}}`
		if err := os.WriteFile(badTokens, []byte(payload), 0o600); err != nil {
			t.Fatal(err)
		}
		pTok := NewModelRelayProxyWithState(badTokens, nil)
		defer pTok.Close()
		if pTok.Addr() != "" {
			t.Fatalf("state with only invalid tokens must stay lazy, got addr %q", pTok.Addr())
		}
		// Calling RouteURL still recovers cleanly with a valid 40-hex lowercase token on 127.0.0.1.
		u := pTok.RouteURL("short")
		if !strings.HasPrefix(u, "http://127.0.0.1:") {
			t.Fatalf("recovered URL = %q", u)
		}
		parts := strings.Split(u, "/mr/")
		if len(parts) != 2 || !validModelRelayToken(parts[1]) {
			t.Fatalf("recovered token invalid in %q", u)
		}
	})

	t.Run("symlink_rejected", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink creation requires elevated privilege on Windows")
		}
		dir := t.TempDir()
		target := filepath.Join(dir, "target.json")
		validTok := strings.Repeat("b", 40)
		origContent := fmt.Sprintf(`{"port":44321,"routes":{"injected":%q}}`, validTok)
		if err := os.WriteFile(target, []byte(origContent), 0o600); err != nil {
			t.Fatal(err)
		}
		sym := filepath.Join(dir, ModelRelayStateFile)
		if err := os.Symlink(target, sym); err != nil {
			t.Fatal(err)
		}
		p := NewModelRelayProxyWithState(sym, nil)
		defer p.Close()
		if p.Addr() != "" {
			t.Fatalf("symlink state must not be loaded or bound eagerly, got addr %q", p.Addr())
		}
		// Even after allocating a route, writeDiskState must refuse to follow or overwrite the symlink target.
		if u := p.RouteURL("legit"); u == "" {
			t.Fatal("RouteURL on proxy with symlink statePath should still serve in-memory")
		}
		got, err := os.ReadFile(target)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != origContent {
			t.Fatalf("symlink target was modified: got %q, want %q", got, origContent)
		}
	})

	t.Run("in_memory_only_when_path_empty", func(t *testing.T) {
		p := NewModelRelayProxy(nil)
		defer p.Close()
		if p.Addr() != "" {
			t.Fatalf("in-memory proxy bound eagerly: %q", p.Addr())
		}
		if u := p.RouteURL("mem_only"); !strings.HasPrefix(u, "http://127.0.0.1:") {
			t.Fatalf("in-memory RouteURL = %q", u)
		}
	})
}

// TestModelRelayConcurrentRouteURLAndPersist exercises concurrent RouteURL calls under -race to verify there are no
// races in route allocation or atomic file persistence.
func TestModelRelayConcurrentRouteURLAndPersist(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "run", ModelRelayStateFile)
	p := NewModelRelayProxyWithState(statePath, nil)
	defer p.Close()

	const workers = 12
	urls := make([]string, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := fmt.Sprintf("provider_%d", i%4)
			urls[i] = p.RouteURL(name)
		}(i)
	}
	wg.Wait()

	for i := range 4 {
		if urls[i] == "" {
			t.Fatalf("provider_%d returned empty URL", i)
		}
		for j := i + 4; j < workers; j += 4 {
			if urls[j] != urls[i] {
				t.Fatalf("provider_%d inconsistent URLs: %q vs %q", i, urls[i], urls[j])
			}
		}
	}
}

// bindFakeModelRelayManagerWithEncoding extends bindFakeModelRelayManager so tests can verify both negotiated gzip
// compression and fallback to plain uncompressed bodies against an older manager that ignores RequestBodyEncodings.
func bindFakeModelRelayManagerWithEncoding(t *testing.T, proxy *ModelRelayProxy, upstream *httptest.Server, acceptGzip bool) (stop func(), offeredEncodings *sync.Map) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	n2mR, n2mW := io.Pipe()
	m2nR, m2nW := io.Pipe()

	nodePeer := rpc.New("node", n2mW)
	nodeMux := streams.New(nodePeer.Notify)
	mgrPeer := rpc.New("mgr", m2nW)
	mgrMux := streams.New(mgrPeer.Notify)
	offered := &sync.Map{}

	mgrPeer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		if method != nodeproto.MethodModelRelayDial {
			return nil, &rpc.Error{Code: "unknown", Message: method}
		}
		var req nodeproto.ModelRelayDial
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &rpc.Error{Code: "bad_request", Message: err.Error()}
		}
		offered.Store(req.Provider, append([]nodeproto.ModelRelayBodyEncoding(nil), req.RequestBodyEncodings...))
		rawConn, err := net.DialTimeout("tcp", upstream.Listener.Addr().String(), 2*time.Second)
		if err != nil {
			return nil, &rpc.Error{Code: "failed", Message: err.Error()}
		}
		tc := rawConn.(*net.TCPConn)
		if err := mgrMux.Open(string(req.ID)); err != nil {
			_ = tc.Close()
			return nil, &rpc.Error{Code: "failed", Message: err.Error()}
		}
		mgrMux.StartHalfClose(string(req.ID), tc, false)
		reply := nodeproto.ModelRelayDialReply{StreamVersion: nodeproto.ModelStreamVersion}
		if acceptGzip && slices.Contains(req.RequestBodyEncodings, nodeproto.ModelRelayBodyEncodingGzip) {
			reply.AcceptedBodyEncoding = nodeproto.ModelRelayBodyEncodingGzip
		}
		return reply, nil
	}
	mgrPeer.OnEvent = func(ev string, p json.RawMessage) { mgrMux.Event(ev, p) }
	nodePeer.OnEvent = func(ev string, p json.RawMessage) { nodeMux.Event(ev, p) }

	go func() { _ = nodePeer.Serve(ctx, m2nR) }()
	go func() { _ = mgrPeer.Serve(ctx, n2mR) }()

	conn := NewModelRelayConn(nodeMux, nodePeer, func() bool { return true })
	proxy.Bind(conn)

	stop = func() {
		proxy.Unbind(conn)
		cancel()
		nodeMux.CloseAll()
		mgrMux.CloseAll()
		_ = n2mW.Close()
		_ = m2nW.Close()
		_ = n2mR.Close()
		_ = m2nR.Close()
	}
	t.Cleanup(stop)
	return stop, offered
}

// TestModelRelayNodeHopByHopGzipNegotiationAndFallback verifies node-side hop-by-hop compression rules (#53158):
//   - when the manager accepts gzip, uncompressed bodies >= 4 KiB are sent gzipped with X-Persona-Model-Relay-Encoding: gzip;
//   - small bodies (< 4 KiB) and bodies that already carry Content-Encoding are sent verbatim without hop-by-hop encoding;
//   - when talking to an older manager (AcceptedBodyEncoding == ""), even the very first large request is sent plain.
func TestModelRelayNodeHopByHopGzipNegotiationAndFallback(t *testing.T) {
	t.Run("negotiated_gzip", func(t *testing.T) {
		var (
			mu          sync.Mutex
			lastHopEnc  string
			lastCE      string
			lastRawBody []byte
		)
		// The fake manager forwards the raw HTTP stream directly to this server so we inspect the exact hop bytes.
		hopReceiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			lastHopEnc = r.Header.Get(nodeproto.ModelRelayBodyEncodingHeader)
			lastCE = r.Header.Get("Content-Encoding")
			lastRawBody = b
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer hopReceiver.Close()

		p := NewModelRelayProxy(nil)
		defer p.Close()
		_, offered := bindFakeModelRelayManagerWithEncoding(t, p, hopReceiver, true)
		base := p.RouteURL("gzip_gw")

		// 1. Large compressible JSON (>= 4 KiB) -> compressed on the wire even on the first request.
		large := bytes.Repeat([]byte(`{"msg":"large-json-context-payload"}`), 400)
		resp, err := http.Post(base+"/v1/messages", "application/json", bytes.NewReader(large))
		if err != nil {
			t.Fatalf("large POST: %v", err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("large POST status=%d, want 200", resp.StatusCode)
		}
		if v, ok := offered.Load("gzip_gw"); !ok || !slices.Contains(v.([]nodeproto.ModelRelayBodyEncoding), nodeproto.ModelRelayBodyEncodingGzip) {
			t.Fatalf("expected node to offer gzip in ModelRelayDial, got %#v", v)
		}
		mu.Lock()
		hopEnc, ce, wire := lastHopEnc, lastCE, append([]byte(nil), lastRawBody...)
		mu.Unlock()
		if hopEnc != string(nodeproto.ModelRelayBodyEncodingGzip) {
			t.Fatalf("hop header = %q, want %q", hopEnc, nodeproto.ModelRelayBodyEncodingGzip)
		}
		if ce != "" {
			t.Fatalf("Content-Encoding = %q, want empty", ce)
		}
		if len(wire) >= len(large)/4 {
			t.Fatalf("expected compressed wire body to be much smaller: wire=%d raw=%d", len(wire), len(large))
		}
		gzr, err := gzip.NewReader(bytes.NewReader(wire))
		if err != nil {
			t.Fatalf("wire body is not valid gzip: %v", err)
		}
		decoded, err := io.ReadAll(gzr)
		_ = gzr.Close()
		if err != nil || !bytes.Equal(decoded, large) {
			t.Fatalf("decompressed wire body mismatch: err=%v len=%d want=%d", err, len(decoded), len(large))
		}

		// 2. Small JSON (< 4 KiB) -> uncompressed without hop header.
		small := []byte(`{"small":true}`)
		resp, err = http.Post(base+"/v1/messages", "application/json", bytes.NewReader(small))
		if err != nil {
			t.Fatalf("small POST: %v", err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		mu.Lock()
		hopEnc, wire = lastHopEnc, append([]byte(nil), lastRawBody...)
		mu.Unlock()
		if hopEnc != "" || !bytes.Equal(wire, small) {
			t.Fatalf("small body should not be compressed: hopEnc=%q wire=%q", hopEnc, wire)
		}

		// 3. Pre-compressed request with Content-Encoding: gzip -> passthrough untouched, no hop header.
		var preBuf bytes.Buffer
		gzw := gzip.NewWriter(&preBuf)
		_, _ = gzw.Write(large)
		_ = gzw.Close()
		req, _ := http.NewRequest(http.MethodPost, base+"/v1/messages", bytes.NewReader(preBuf.Bytes()))
		req.Header.Set("Content-Encoding", "gzip")
		resp, err = http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("precompressed POST: %v", err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		mu.Lock()
		hopEnc, ce, wire = lastHopEnc, lastCE, append([]byte(nil), lastRawBody...)
		mu.Unlock()
		if hopEnc != "" || ce != "gzip" || !bytes.Equal(wire, preBuf.Bytes()) {
			t.Fatalf("precompressed passthrough failed: hopEnc=%q ce=%q len=%d want=%d", hopEnc, ce, len(wire), preBuf.Len())
		}
	})

	t.Run("legacy_manager_fallback_plain", func(t *testing.T) {
		var (
			mu          sync.Mutex
			lastHopEnc  string
			lastRawBody []byte
		)
		hopReceiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			lastHopEnc = r.Header.Get(nodeproto.ModelRelayBodyEncodingHeader)
			lastRawBody = b
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer hopReceiver.Close()

		p := NewModelRelayProxy(nil)
		defer p.Close()
		bindFakeModelRelayManagerWithEncoding(t, p, hopReceiver, false)
		base := p.RouteURL("legacy_gw")

		large := bytes.Repeat([]byte(`{"msg":"legacy-manager-plain-payload"}`), 400)
		resp, err := http.Post(base+"/v1/messages", "application/json", bytes.NewReader(large))
		if err != nil {
			t.Fatalf("legacy manager large POST: %v", err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("legacy manager status=%d, want 200", resp.StatusCode)
		}
		mu.Lock()
		hopEnc, wire := lastHopEnc, append([]byte(nil), lastRawBody...)
		mu.Unlock()
		if hopEnc != "" || !bytes.Equal(wire, large) {
			t.Fatalf("legacy manager received compressed/altered body: hopEnc=%q len=%d want=%d", hopEnc, len(wire), len(large))
		}
	})

	t.Run("unknown_future_encoding_falls_back_plain", func(t *testing.T) {
		var (
			mu          sync.Mutex
			lastHopEnc  string
			lastRawBody []byte
		)
		hopReceiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			lastHopEnc = r.Header.Get(nodeproto.ModelRelayBodyEncodingHeader)
			lastRawBody = b
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer hopReceiver.Close()

		ctx, cancel := context.WithCancel(context.Background())
		n2mR, n2mW := io.Pipe()
		m2nR, m2nW := io.Pipe()
		nodePeer := rpc.New("node", n2mW)
		nodeMux := streams.New(nodePeer.Notify)
		mgrPeer := rpc.New("mgr", m2nW)
		mgrMux := streams.New(mgrPeer.Notify)
		mgrPeer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
			if method != nodeproto.MethodModelRelayDial {
				return nil, &rpc.Error{Code: "unknown", Message: method}
			}
			var req nodeproto.ModelRelayDial
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, &rpc.Error{Code: "bad_request", Message: err.Error()}
			}
			rawConn, err := net.DialTimeout("tcp", hopReceiver.Listener.Addr().String(), 2*time.Second)
			if err != nil {
				return nil, &rpc.Error{Code: "failed", Message: err.Error()}
			}
			tc := rawConn.(*net.TCPConn)
			if err := mgrMux.Open(string(req.ID)); err != nil {
				_ = tc.Close()
				return nil, &rpc.Error{Code: "failed", Message: err.Error()}
			}
			mgrMux.StartHalfClose(string(req.ID), tc, false)
			// Simulate a newer manager returning an unknown future encoding name.
			return nodeproto.ModelRelayDialReply{
				StreamVersion:        nodeproto.ModelStreamVersion,
				AcceptedBodyEncoding: nodeproto.ModelRelayBodyEncoding("zstd"),
			}, nil
		}
		mgrPeer.OnEvent = func(ev string, p json.RawMessage) { mgrMux.Event(ev, p) }
		nodePeer.OnEvent = func(ev string, p json.RawMessage) { nodeMux.Event(ev, p) }
		go func() { _ = nodePeer.Serve(ctx, m2nR) }()
		go func() { _ = mgrPeer.Serve(ctx, n2mR) }()

		p := NewModelRelayProxy(nil)
		conn := NewModelRelayConn(nodeMux, nodePeer, func() bool { return true })
		p.Bind(conn)
		t.Cleanup(func() {
			p.Unbind(conn)
			_ = p.Close()
			cancel()
			nodeMux.CloseAll()
			mgrMux.CloseAll()
			_ = n2mW.Close()
			_ = m2nW.Close()
			_ = n2mR.Close()
			_ = m2nR.Close()
		})

		base := p.RouteURL("future_gw")
		large := bytes.Repeat([]byte(`{"msg":"unknown-future-encoding-plain"}`), 400)
		resp, err := http.Post(base+"/v1/messages", "application/json", bytes.NewReader(large))
		if err != nil {
			t.Fatalf("future encoding POST: %v", err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("future encoding status=%d, want 200", resp.StatusCode)
		}
		mu.Lock()
		hopEnc, wire := lastHopEnc, append([]byte(nil), lastRawBody...)
		mu.Unlock()
		if hopEnc != "" || !bytes.Equal(wire, large) {
			t.Fatalf("unknown future encoding must fall back plain: hopEnc=%q len=%d want=%d", hopEnc, len(wire), len(large))
		}
	})
}

// TestModelRelayReconnectToLegacyManagerNeverSendsStaleGzip verifies the P2-1 fix:
//  1. A node connected to a gzip-capable manager negotiates gzip and compresses large bodies.
//  2. When the node reconnects to an older manager that does not accept gzip (both sequentially and mid-request right
//     after capturing the old conn), the legacy manager NEVER receives a gzip-compressed body or
//     X-Persona-Model-Relay-Encoding header; it strictly receives the plain uncompressed body.
func TestModelRelayReconnectToLegacyManagerNeverSendsStaleGzip(t *testing.T) {
	var (
		mu             sync.Mutex
		newMgrHopEnc   string
		legacyMgrHop   string
		legacyMgrBody  []byte
		legacyMgrCalls atomic.Int32
	)
	newMgrReceiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		mu.Lock()
		newMgrHopEnc = r.Header.Get(nodeproto.ModelRelayBodyEncodingHeader)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"mgr":"new"}`))
	}))
	defer newMgrReceiver.Close()

	legacyMgrReceiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		legacyMgrCalls.Add(1)
		mu.Lock()
		legacyMgrHop = r.Header.Get(nodeproto.ModelRelayBodyEncodingHeader)
		legacyMgrBody = b
		mu.Unlock()
		if r.Header.Get(nodeproto.ModelRelayBodyEncodingHeader) != "" {
			http.Error(w, "legacy manager received internal hop encoding header", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"mgr":"legacy"}`))
	}))
	defer legacyMgrReceiver.Close()

	p := NewModelRelayProxy(nil)
	defer p.Close()

	// Step 1: Connect to gzip-capable manager and warm up positive gzip negotiation on conn1.
	stopNew, _ := bindFakeModelRelayManagerWithEncoding(t, p, newMgrReceiver, true)
	base := p.RouteURL("reconnect_gw")
	large := bytes.Repeat([]byte(`{"msg":"reconnect-gzip-to-legacy-payload"}`), 400)

	resp, err := http.Post(base+"/v1/messages", "application/json", bytes.NewReader(large))
	if err != nil {
		t.Fatalf("new manager POST: %v", err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("new manager status=%d, want 200", resp.StatusCode)
	}
	mu.Lock()
	gotNewHop := newMgrHopEnc
	mu.Unlock()
	if gotNewHop != string(nodeproto.ModelRelayBodyEncodingGzip) {
		t.Fatalf("new manager hop header = %q, want %q", gotNewHop, nodeproto.ModelRelayBodyEncodingGzip)
	}
	staleConn := p.conn.Load()
	if enc, ok := staleConn.negotiatedBodyEncoding(); !ok || enc != nodeproto.ModelRelayBodyEncodingGzip {
		t.Fatalf("staleConn negotiatedBodyEncoding = (%q, %v), want (gzip, true)", enc, ok)
	}

	// Step 2: Reconnect to legacy manager (AcceptedBodyEncoding == "").
	stopNew()
	bindFakeModelRelayManagerWithEncoding(t, p, legacyMgrReceiver, false)

	// Subcase A: Directly simulate the race where a request captured staleConn (gzip=true) right before Bind swapped in
	// the legacy connection. roundTripCompressible must detect the replacement and send plain bytes to the legacy manager.
	rt := &modelRelayCompressionTransport{proxy: p, provider: "reconnect_gw"}
	raceReq, err := http.NewRequest(http.MethodPost, "http://hub-model-stream.local/v1/messages", bytes.NewReader(large))
	if err != nil {
		t.Fatal(err)
	}
	raceReq.Header.Set("Content-Type", "application/json")
	raceResp, err := rt.roundTripCompressible(raceReq, staleConn)
	if err != nil {
		t.Fatalf("race roundTripCompressible failed: %v", err)
	}
	_, _ = io.ReadAll(raceResp.Body)
	_ = raceResp.Body.Close()
	if raceResp.StatusCode != http.StatusOK {
		t.Fatalf("race status=%d, want 200", raceResp.StatusCode)
	}
	mu.Lock()
	gotLegacyHop, gotLegacyBody := legacyMgrHop, append([]byte(nil), legacyMgrBody...)
	mu.Unlock()
	if gotLegacyHop != "" || !bytes.Equal(gotLegacyBody, large) {
		t.Fatalf("legacy manager saw stale gzip during race: hop=%q bodyLen=%d want=%d", gotLegacyHop, len(gotLegacyBody), len(large))
	}

	// Subcase B: Subsequent request over the stable loopback URL also sends plain bytes with no hop header.
	resp2, err := http.Post(base+"/v1/messages", "application/json", bytes.NewReader(large))
	if err != nil {
		t.Fatalf("legacy manager HTTP POST: %v", err)
	}
	_, _ = io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("legacy manager HTTP status=%d, want 200", resp2.StatusCode)
	}
	mu.Lock()
	gotLegacyHop, gotLegacyBody = legacyMgrHop, append([]byte(nil), legacyMgrBody...)
	mu.Unlock()
	if gotLegacyHop != "" || !bytes.Equal(gotLegacyBody, large) {
		t.Fatalf("legacy manager saw gzip after reconnect: hop=%q bodyLen=%d want=%d", gotLegacyHop, len(gotLegacyBody), len(large))
	}
	if legacyMgrCalls.Load() != 2 {
		t.Fatalf("expected 2 requests on legacy manager, got %d", legacyMgrCalls.Load())
	}

	// Subcase C: Even if a caller directly invokes staleConn's transport after reconnect while staleConn is closed,
	// it fails closed with errModelRelayOffline rather than dialing the live legacy manager with a gzipped body.
	staleReq, _ := http.NewRequest(http.MethodPost, "http://hub-model-stream.local/v1/messages", bytes.NewReader(large))
	staleReq.Header.Set(nodeproto.ModelRelayBodyEncodingHeader, string(nodeproto.ModelRelayBodyEncodingGzip))
	if staleResp, err := staleConn.transportFor("reconnect_gw").RoundTrip(staleReq); err == nil {
		_ = staleResp.Body.Close()
		t.Fatal("expected closed staleConn transport to fail, got nil error")
	}
	if legacyMgrCalls.Load() != 2 {
		t.Fatalf("closed staleConn unexpectedly dialed legacy manager: calls=%d, want 2", legacyMgrCalls.Load())
	}
}
