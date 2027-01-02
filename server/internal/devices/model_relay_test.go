package devices

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/netdiag"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/streams"
)

// modelRelayRig connects a real devices.Devices manager to a node-side netdiag.ModelRelayProxy over an in-memory
// rpc.Peer + streams.Mux link so end-to-end HTTP/1.1, SSE streaming, cancellation, reconnect, and security boundaries
// exercise the exact production wire path.
type modelRelayRig struct {
	t        *testing.T
	devs     *Devices
	machine  *Machine
	proxy    *netdiag.ModelRelayProxy
	mu       sync.Mutex
	nodePeer *rpc.Peer
	nodeMux  *streams.Mux
	conn     *netdiag.ModelRelayConn
	cancel   context.CancelFunc
	n2mW     *io.PipeWriter
	m2nW     *io.PipeWriter
}

func newModelRelayRig(t *testing.T, resolve func(ctx context.Context, machine, provider string) (ModelRelayTarget, error), pending []string) *modelRelayRig {
	t.Helper()
	d := New(Options{
		ModelRelayResolve: resolve,
		Logf:              func(string, ...any) {},
	})
	d.mu.Lock()
	rawMachine, _ := json.Marshal(MachineConfig{ID: "remote-1", Name: "Remote One", Kind: "link"})
	d.cfg = devicewire.Config{
		Machines: []json.RawMessage{rawMachine},
		Pending:  pending,
	}
	d.got = true
	m := newMachine(d, MachineConfig{ID: "remote-1", Name: "Remote One", Kind: "link"})
	d.entries = []*Machine{m}
	d.byID = map[string]*Machine{"remote-1": m}
	d.mu.Unlock()

	proxy := netdiag.NewModelRelayProxy(nil)
	t.Cleanup(func() {
		_ = proxy.Close()
		d.modelRelayCutAll("test cleanup")
	})

	rig := &modelRelayRig{
		t:       t,
		devs:    d,
		machine: m,
		proxy:   proxy,
	}
	rig.connect(true)
	t.Cleanup(rig.disconnect)
	return rig
}

func (r *modelRelayRig) connect(managerAnnounces bool) {
	r.t.Helper()
	r.disconnect()

	ctx, cancel := context.WithCancel(context.Background())
	n2mR, n2mW := io.Pipe()
	m2nR, m2nW := io.Pipe()

	mgrPeer := rpc.New("mgr", m2nW)
	mgrPeer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if method == nodeproto.MethodModelRelayDial {
			ctx = context.WithValue(ctx, modelRelayPeerKey{}, mgrPeer)
		}
		return r.machine.onRequest(ctx, method, params)
	}
	mgrPeer.OnEvent = func(event string, params json.RawMessage) {
		r.machine.dispatchPeerEvent(mgrPeer, event, params)
	}

	nodePeer := rpc.New("node", n2mW)
	nodeMux := streams.New(nodePeer.Notify)
	nodePeer.OnEvent = func(event string, params json.RawMessage) {
		nodeMux.Event(event, params)
	}

	r.machine.mu.Lock()
	r.machine.peer = mgrPeer
	r.machine.online = true
	r.machine.info = proto.NodeInfo{
		Protocol:     nodeproto.Version,
		Capabilities: []string{nodeproto.ModelRelay},
	}
	r.machine.mu.Unlock()

	go func() { _ = mgrPeer.Serve(ctx, n2mR) }()
	go func() { _ = nodePeer.Serve(ctx, m2nR) }()

	conn := netdiag.NewModelRelayConn(nodeMux, nodePeer, func() bool { return managerAnnounces })
	r.proxy.Bind(conn)

	r.mu.Lock()
	r.nodePeer = nodePeer
	r.nodeMux = nodeMux
	r.conn = conn
	r.cancel = cancel
	r.n2mW = n2mW
	r.m2nW = m2nW
	r.mu.Unlock()
}

func (r *modelRelayRig) disconnect() {
	r.mu.Lock()
	cancel := r.cancel
	conn := r.conn
	nodeMux := r.nodeMux
	n2mW := r.n2mW
	m2nW := r.m2nW
	r.cancel, r.conn, r.nodeMux, r.nodePeer, r.n2mW, r.m2nW = nil, nil, nil, nil, nil, nil
	r.mu.Unlock()

	if conn != nil {
		r.proxy.Unbind(conn)
	}
	if nodeMux != nil {
		nodeMux.CloseAll()
	}
	if cancel != nil {
		cancel()
	}
	if n2mW != nil {
		_ = n2mW.Close()
	}
	if m2nW != nil {
		_ = m2nW.Close()
	}
	r.devs.modelRelayCutMachine(r.machine, "disconnected")
}

// End-to-end JSON POST, large body, upstream 4xx/5xx passthrough, and header preservation over streams.Mux.
func TestModelRelayEndToEndJSONAndErrors(t *testing.T) {
	var gotPath, gotQuery, gotAuth, gotCustom string
	var gotBodyLen int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotAuth = r.Header.Get("x-api-key")
		gotCustom = r.Header.Get("X-Custom-Test")
		gotBodyLen = len(body)
		switch r.URL.Path {
		case "/api/v1/messages":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Upstream-Trace", "trace-42")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprintf(w, `{"ok":true,"bytes":%d}`, len(body))
		case "/api/v1/rate-limited":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"rate_limit"}`))
		case "/api/v1/server-error":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`upstream exploded`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	var resolvedMachine, resolvedProvider string
	rig := newModelRelayRig(t, func(_ context.Context, machine, provider string) (ModelRelayTarget, error) {
		resolvedMachine, resolvedProvider = machine, provider
		if provider != "local_gw" {
			return ModelRelayTarget{}, &rpc.Error{Code: string(nodeproto.ModelRelayCodeNotFound), Message: "unknown"}
		}
		return NewModelRelayTarget(upstream.URL+"/api", "", ""), nil
	}, nil)

	base := rig.proxy.RouteURL("local_gw")
	if !strings.HasPrefix(base, "http://127.0.0.1:") || !strings.Contains(base, "/mr/") {
		t.Fatalf("unexpected loopback relay URL: %q", base)
	}

	// Large JSON payload (>1 MiB) verifies multi-chunk streaming + window acks.
	payload := bytes.Repeat([]byte("a"), 1200*1024)
	req, err := http.NewRequest(http.MethodPost, base+"/v1/messages?beta=true", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", "sk-test-relay-key")
	req.Header.Set("X-Custom-Test", "hello-relay")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST through model relay: %v", err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%q", resp.StatusCode, respBody)
	}
	if resp.Header.Get("X-Upstream-Trace") != "trace-42" {
		t.Fatalf("upstream response header missing: %v", resp.Header)
	}
	if resolvedMachine != "remote-1" || resolvedProvider != "local_gw" {
		t.Fatalf("resolver saw machine=%q provider=%q", resolvedMachine, resolvedProvider)
	}
	if gotPath != "/api/v1/messages" || gotQuery != "beta=true" || gotAuth != "sk-test-relay-key" || gotCustom != "hello-relay" || gotBodyLen != len(payload) {
		t.Fatalf("upstream received path=%q query=%q auth=%q custom=%q bodyLen=%d", gotPath, gotQuery, gotAuth, gotCustom, gotBodyLen)
	}
	if !strings.Contains(string(respBody), fmt.Sprintf(`"bytes":%d`, len(payload))) {
		t.Fatalf("unexpected response body: %q", respBody)
	}

	// Upstream 4xx and 5xx are passed through faithfully.
	for _, tc := range []struct {
		path   string
		status int
		want   string
	}{
		{"/v1/rate-limited", http.StatusTooManyRequests, "rate_limit"},
		{"/v1/server-error", http.StatusInternalServerError, "upstream exploded"},
	} {
		r, err := http.Post(base+tc.path, "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatalf("%s: %v", tc.path, err)
		}
		b, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if r.StatusCode != tc.status || !strings.Contains(string(b), tc.want) {
			t.Fatalf("%s: got status=%d body=%q, want %d containing %q", tc.path, r.StatusCode, b, tc.status, tc.want)
		}
	}
}

// Multi-chunk SSE response must flush event-by-event immediately without waiting for the upstream handler to exit,
// and client cancellation must propagate promptly to cancel the upstream request context.
func TestModelRelaySSEStreamingAndCancel(t *testing.T) {
	gate := make(chan struct{})
	upstreamCanceled := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		flusher, ok := w.(http.Flusher)
		if !ok {
			return
		}
		_, _ = fmt.Fprint(w, "event: message_start\ndata: {\"seq\":1}\n\n")
		flusher.Flush()

		select {
		case <-gate:
			_, _ = fmt.Fprint(w, "event: content_block_delta\ndata: {\"seq\":2}\n\n")
			flusher.Flush()
		case <-r.Context().Done():
			close(upstreamCanceled)
			return
		}
		<-r.Context().Done()
		close(upstreamCanceled)
	}))
	defer upstream.Close()

	rig := newModelRelayRig(t, func(_ context.Context, _, _ string) (ModelRelayTarget, error) {
		return NewModelRelayTarget(upstream.URL, "", ""), nil
	}, nil)
	base := rig.proxy.RouteURL("claude_gw")

	reqCtx, cancelReq := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, base+"/v1/messages", strings.NewReader(`{"stream":true}`))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("SSE request: %v", err)
	}
	defer resp.Body.Close()

	reader := bufio.NewReader(resp.Body)
	readEvent := func() string {
		t.Helper()
		ch := make(chan string, 1)
		go func() {
			var sb strings.Builder
			for {
				line, err := reader.ReadString('\n')
				if err != nil {
					ch <- sb.String()
					return
				}
				sb.WriteString(line)
				if line == "\n" {
					ch <- sb.String()
					return
				}
			}
		}()
		select {
		case ev := <-ch:
			return ev
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for flushed SSE event (buffering bug)")
			return ""
		}
	}

	ev1 := readEvent()
	if !strings.Contains(ev1, `"seq":1`) {
		t.Fatalf("first SSE event = %q, want seq:1", ev1)
	}
	close(gate)
	ev2 := readEvent()
	if !strings.Contains(ev2, `"seq":2`) {
		t.Fatalf("second SSE event = %q, want seq:2", ev2)
	}

	// Cancel mid-stream and verify the upstream handler observes context cancellation.
	cancelReq()
	select {
	case <-upstreamCanceled:
	case <-time.After(5 * time.Second):
		t.Fatal("upstream request context was not canceled when client disconnected")
	}
}

// Reconnecting the node↔manager link must recover transparently on the exact same stable loopback URL.
func TestModelRelayReconnectRecovery(t *testing.T) {
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := hits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"hit":%d}`, n)
	}))
	defer upstream.Close()

	rig := newModelRelayRig(t, func(_ context.Context, _, _ string) (ModelRelayTarget, error) {
		return NewModelRelayTarget(upstream.URL, "", ""), nil
	}, nil)
	base := rig.proxy.RouteURL("codex_gw")

	callOnce := func() (int, string, error) {
		client := &http.Client{Timeout: 5 * time.Second}
		resp, err := client.Get(base + "/v1/responses")
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), nil
	}

	if code, body, err := callOnce(); err != nil || code != http.StatusOK || !strings.Contains(body, `"hit":1`) {
		t.Fatalf("initial call: code=%d body=%q err=%v", code, body, err)
	}

	// Simulate persona-link disconnect: requests fail cleanly with 503.
	rig.disconnect()
	if code, _, err := callOnce(); err == nil && code != http.StatusServiceUnavailable && code != http.StatusBadGateway {
		t.Fatalf("while disconnected: expected 503/502, got %d", code)
	}

	// Reconnect on a brand-new rpc.Peer + streams.Mux: same loopback URL works without changing env/settings.
	rig.connect(true)
	if same := rig.proxy.RouteURL("codex_gw"); same != base {
		t.Fatalf("loopback URL changed across reconnect: %q != %q", same, base)
	}
	if code, body, err := callOnce(); err != nil || code != http.StatusOK || !strings.Contains(body, `"hit":2`) {
		t.Fatalf("post-reconnect call: code=%d body=%q err=%v", code, body, err)
	}
}

// Simulates a full persona-node hot-upgrade / process restart: the old ModelRelayProxy closes and a brand-new
// ModelRelayProxy starts from the same persisted model-relay.json. Without calling RouteURL on the new proxy,
// an already-running Agent client keeps hitting its original loopback URL transparently once the manager reconnects
// (#53041).
func TestModelRelayHotRestartPreservesPortAndTokenWithoutRouteURL(t *testing.T) {
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"hit":%d,"path":%q}`, n, r.URL.Path)
	}))
	defer upstream.Close()

	statePath := filepath.Join(t.TempDir(), "run", netdiag.ModelRelayStateFile)
	rig := newModelRelayRig(t, func(_ context.Context, _, _ string) (ModelRelayTarget, error) {
		return NewModelRelayTarget(upstream.URL, "", ""), nil
	}, nil)

	// Swap rig.proxy to a state-backed generation-1 proxy and bind the manager link.
	_ = rig.proxy.Close()
	rig.proxy = netdiag.NewModelRelayProxyWithState(statePath, nil)
	rig.connect(true)

	base := rig.proxy.RouteURL("claude_gw")
	if base == "" {
		t.Fatal("gen1 RouteURL returned empty")
	}

	callOnce := func() (int, string, error) {
		client := &http.Client{Timeout: 5 * time.Second}
		resp, err := client.Get(base + "/v1/messages")
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), nil
	}

	if code, body, err := callOnce(); err != nil || code != http.StatusOK || !strings.Contains(body, `"hit":1`) {
		t.Fatalf("gen1 call: code=%d body=%q err=%v", code, body, err)
	}

	// Simulate persona-node hot-upgrade: disconnect, close old proxy (releasing 127.0.0.1:<port>),
	// construct fresh generation-2 proxy from statePath, reconnect manager link, and NEVER call RouteURL.
	rig.disconnect()
	if err := rig.proxy.Close(); err != nil {
		t.Fatalf("gen1 proxy.Close: %v", err)
	}
	rig.proxy = netdiag.NewModelRelayProxyWithState(statePath, nil)
	t.Cleanup(func() { _ = rig.proxy.Close() })

	// While unbound before manager reconnects, the restored listener answers 503 (fail-closed, not ECONNREFUSED).
	if code, _, err := callOnce(); err != nil || code != http.StatusServiceUnavailable {
		t.Fatalf("unbound gen2 call: code=%d err=%v, want 503", code, err)
	}

	rig.connect(true)
	if code, body, err := callOnce(); err != nil || code != http.StatusOK || !strings.Contains(body, `"hit":2`) {
		t.Fatalf("gen2 call before RouteURL: code=%d body=%q err=%v", code, body, err)
	}
	if same := rig.proxy.RouteURL("claude_gw"); same != base {
		t.Fatalf("gen2 RouteURL drifted: got %q, want %q", same, base)
	}
}

// Security boundaries: reserved method/stream spoofing blocked, path traversal rejected, cross-origin redirects
// blocked, pending/revoked/unauthorized machines refused, and unknown tokens return 404.
func TestModelRelaySecurityBoundaries(t *testing.T) {
	// 1. Generic hub relay / Devices.Call and hubEventBlocked must reject model.relay.* and model-* frames.
	if !hubEventBlocked(nodeproto.MethodModelRelayDial, json.RawMessage(`{}`)) {
		t.Fatal("hubEventBlocked must block model.relay.dial")
	}
	if !hubEventBlocked(streams.EventData, json.RawMessage(`{"id":"model-nabc-1","data":"AA=="}`)) {
		t.Fatal("hubEventBlocked must block model-* stream.data")
	}
	if !hubEventBlocked(streams.EventClose, json.RawMessage(`{"ID":"model-nabc-1","abort":true}`)) {
		t.Fatal("hubEventBlocked must block case-variant ID for model-* stream")
	}
	if hubEventBlocked(streams.EventData, json.RawMessage(`{"id":"port-1","data":"AA=="}`)) {
		t.Fatal("hubEventBlocked must not block ordinary port-* streams")
	}

	d := New(Options{Logf: func(string, ...any) {}})
	_, err := d.Call(context.Background(), devicewire.NodeCall{
		MachineID: "remote-1",
		Method:    nodeproto.MethodModelRelayDial,
		Params:    json.RawMessage(`{}`),
	})
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "forbidden" {
		t.Fatalf("Devices.Call(model.relay.dial) = %v, want forbidden rpc.Error", err)
	}
	_, err = d.CallNode(context.Background(), "remote-1", nodeproto.MethodModelRelayDial, json.RawMessage(`{}`))
	if !errors.As(err, &re) || re.Code != "forbidden" {
		t.Fatalf("Devices.CallNode(model.relay.dial) = %v, want forbidden rpc.Error", err)
	}

	// 2. Cross-origin redirect and path traversal are blocked.
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("secret-other-host"))
	}))
	defer other.Close()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/redirect-cross" {
			http.Redirect(w, r, other.URL+"/steal", http.StatusFound)
			return
		}
		if r.URL.Path == "/v1/redirect-same" {
			http.Redirect(w, r, "/v1/ok", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok:" + r.URL.Path))
	}))
	defer upstream.Close()

	rig := newModelRelayRig(t, func(_ context.Context, _, provider string) (ModelRelayTarget, error) {
		if provider == "allowed" {
			return NewModelRelayTarget(upstream.URL, "", ""), nil
		}
		return ModelRelayTarget{}, &rpc.Error{Code: string(nodeproto.ModelRelayCodeForbidden), Message: "out of scope"}
	}, nil)

	base := rig.proxy.RouteURL("allowed")
	noFollow := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	// Cross-origin 302 must turn into 502 and never leak Location to another origin.
	resp, err := noFollow.Get(base + "/v1/redirect-cross")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("cross-origin redirect status = %d, want 502", resp.StatusCode)
	}

	// Same-origin 302 stays allowed and rewrites Location into the node's `/mr/<token>` namespace.
	resp, err = noFollow.Get(base + "/v1/redirect-same")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("same-origin redirect status = %d, want 302", resp.StatusCode)
	}
	wantPrefix := strings.TrimPrefix(base, "http://"+rig.proxy.Addr())
	if loc := resp.Header.Get("Location"); loc != wantPrefix+"/v1/ok" {
		t.Fatalf("same-origin redirect Location = %q, want %q", loc, wantPrefix+"/v1/ok")
	}

	// Path traversal (raw encoded dot-dot / slash) must be rejected with 400.
	for _, bad := range []string{"/v1/%2e%2e/secret", "/v1/a%2fb", "/v1/a%5cb"} {
		resp, err := noFollow.Get(base + bad)
		if err != nil {
			t.Fatalf("GET %s: %v", bad, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("traversal %q status = %d, want 400", bad, resp.StatusCode)
		}
	}

	// Unknown opaque token must return 404.
	resp, err = noFollow.Get("http://" + rig.proxy.Addr() + "/mr/0000000000000000000000000000000000000000/v1/messages")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown token status = %d, want 404", resp.StatusCode)
	}

	// 3. Direct RPC rejection checks: URL/host in provider field, pending machine, out-of-scope provider.
	rawBad, _ := json.Marshal(nodeproto.ModelRelayDial{
		ID:            nodeproto.ModelStreamInitiatorPrefix + "abc-1",
		Provider:      "http://169.254.169.254/latest",
		StreamVersion: nodeproto.ModelStreamVersion,
	})
	if _, err := rig.machine.onModelRelayDial(context.Background(), rawBad); err == nil {
		t.Fatal("expected provider containing URL to be refused")
	}

	pendingRig := newModelRelayRig(t, func(_ context.Context, _, _ string) (ModelRelayTarget, error) {
		return NewModelRelayTarget(upstream.URL, "", ""), nil
	}, []string{"remote-1"})
	rawPending, _ := json.Marshal(nodeproto.ModelRelayDial{
		ID:            nodeproto.ModelStreamInitiatorPrefix + "pend-1",
		Provider:      "allowed",
		StreamVersion: nodeproto.ModelStreamVersion,
	})
	_, err = pendingRig.machine.onModelRelayDial(context.Background(), rawPending)
	if !errors.As(err, &re) || re.Code != string(nodeproto.ModelRelayCodePending) {
		t.Fatalf("pending machine dial = %v, want %s", err, nodeproto.ModelRelayCodePending)
	}
}

// Regression test for P1 leak: when relay streams finish (either via Connection: close or link disconnect),
// singleConnListener and http.Server must close promptly so Serve goroutines exit and activeCount/serveCount drop to 0.
func TestModelRelayServeLoopClosesCleanlyWithoutLeak(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Connection", "close")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"done":true}`))
	}))
	defer upstream.Close()

	rig := newModelRelayRig(t, func(_ context.Context, _, _ string) (ModelRelayTarget, error) {
		return NewModelRelayTarget(upstream.URL, "", ""), nil
	}, nil)
	base := rig.proxy.RouteURL("leak_check_gw")

	client := &http.Client{
		Transport: &http.Transport{DisableKeepAlives: true},
		Timeout:   5 * time.Second,
	}
	for range 5 {
		req, err := http.NewRequest(http.MethodPost, base+"/v1/messages", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Close = true
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
	}

	// Unbind closes idle pooled connections on the node proxy so the underlying model-* stream closes cleanly;
	// verify all manager-side Serve goroutines and active sessions drain to 0 (no listener/server goroutine leak).
	rig.proxy.Unbind(rig.conn)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	for {
		if rig.devs.modelRelay.serveCount.Load() == 0 && rig.devs.modelRelay.activeCount.Load() == 0 {
			return
		}
		select {
		case <-timeout.C:
			t.Fatalf("relay Serve loop leaked after stream close: serveCount=%d activeCount=%d",
				rig.devs.modelRelay.serveCount.Load(), rig.devs.modelRelay.activeCount.Load())
		case <-tick.C:
		}
	}
}

// Regression test for P2: model-* stream frames must bypass the general per-machine session event queue (like net-*),
// so a stalled ordinary event callback never delays or disconnects active HTTP/SSE model relay traffic.
func TestModelRelayBypassesStalledSessionEventQueue(t *testing.T) {
	t.Setenv(EnvAsyncEventQueue, "1")
	entered, gate := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"bypass":true}`))
	}))
	defer upstream.Close()

	d := New(Options{
		ModelRelayResolve: func(_ context.Context, _, _ string) (ModelRelayTarget, error) {
			return NewModelRelayTarget(upstream.URL, "", ""), nil
		},
		OnEvent: func(_, event string, _ json.RawMessage) bool {
			if event == "slow.gate" {
				close(entered)
				<-gate
				return true
			}
			return true
		},
		Logf: func(string, ...any) {},
	})
	d.mu.Lock()
	rawMachine, _ := json.Marshal(MachineConfig{ID: "remote-q", Name: "Remote Queue", Kind: "link"})
	d.cfg = devicewire.Config{Machines: []json.RawMessage{rawMachine}}
	d.got = true
	m := newMachine(d, MachineConfig{ID: "remote-q", Name: "Remote Queue", Kind: "link"})
	m.ctx, m.stop = context.WithCancel(context.Background())
	d.entries = []*Machine{m}
	d.byID = map[string]*Machine{"remote-q": m}
	d.mu.Unlock()
	q := m.ensureEventQueue()
	t.Cleanup(func() {
		release()
		m.stop()
		_ = q.waitDone(5 * time.Second)
		d.modelRelayCutAll("test cleanup")
	})

	proxy := netdiag.NewModelRelayProxy(nil)
	t.Cleanup(func() { _ = proxy.Close() })

	rig := &modelRelayRig{t: t, devs: d, machine: m, proxy: proxy}
	rig.connect(true)
	t.Cleanup(rig.disconnect)

	// Stall the session event queue worker on a slow ordinary event.
	m.dispatchPeerEvent(nil, "slow.gate", json.RawMessage(`{}`))
	<-entered

	// Model relay requests must complete immediately despite the stalled session event queue.
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(proxy.RouteURL("claude_gw") + "/v1/messages")
	if err != nil {
		t.Fatalf("model relay request blocked by stalled session event queue: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"bypass":true`) {
		t.Fatalf("unexpected response while queue stalled: status=%d body=%q", resp.StatusCode, string(body))
	}
}

// Regression test for P2: same-origin 3xx redirects (both root-relative and absolute same-origin, including upstreams
// with a non-root basePath) are rewritten back into `/mr/<token>` so remote clients following redirects stay inside the
// relay, while cross-origin redirects or redirects escaping basePath are blocked with 502.
func TestModelRelaySameOriginRedirectRewrite(t *testing.T) {
	var upstreamURL string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/gw/v1/rel-redirect":
			http.Redirect(w, r, "/gw/v1/final?from=rel", http.StatusFound)
		case "/gw/v1/abs-redirect":
			http.Redirect(w, r, upstreamURL+"/gw/v1/final?from=abs", http.StatusTemporaryRedirect)
		case "/gw/v1/escape-base":
			http.Redirect(w, r, "/outside/secret", http.StatusFound)
		case "/gw/v1/final":
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprintf(w, "reached:%s?%s", r.URL.Path, r.URL.RawQuery)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	upstreamURL = upstream.URL

	rig := newModelRelayRig(t, func(_ context.Context, _, _ string) (ModelRelayTarget, error) {
		return NewModelRelayTarget(upstream.URL+"/gw", "", ""), nil
	}, nil)
	base := rig.proxy.RouteURL("redirect_gw")
	prefix := strings.TrimPrefix(base, "http://"+rig.proxy.Addr())

	// Auto-following client must complete both root-relative and absolute same-origin 3xx hops inside `/mr/<token>`.
	var hops []string
	follow := &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(req *http.Request, _ []*http.Request) error {
			hops = append(hops, req.URL.String())
			if req.URL.Host != rig.proxy.Addr() || !strings.HasPrefix(req.URL.Path, prefix+"/") {
				return fmt.Errorf("redirect escaped relay namespace: %s", req.URL.String())
			}
			return nil
		},
	}

	for _, tc := range []struct {
		path string
		want string
	}{
		{"/v1/rel-redirect", "reached:/gw/v1/final?from=rel"},
		{"/v1/abs-redirect", "reached:/gw/v1/final?from=abs"},
	} {
		hops = nil
		resp, err := follow.Get(base + tc.path)
		if err != nil {
			t.Fatalf("GET %s failed: %v (hops=%v)", tc.path, err, hops)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || string(body) != tc.want {
			t.Fatalf("GET %s = %d %q, want 200 %q (hops=%v)", tc.path, resp.StatusCode, string(body), tc.want, hops)
		}
		if len(hops) != 1 {
			t.Fatalf("GET %s expected 1 followed hop inside relay, got %v", tc.path, hops)
		}
	}

	// Redirect escaping upstream basePath (`/outside/secret`) must be blocked with 502.
	noFollow := &http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := noFollow.Get(base + "/v1/escape-base")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("escape-base redirect status = %d, want 502", resp.StatusCode)
	}
}

// Regression test for P2: if a machine disconnects or is revoked while onModelRelayDial is resolving its provider,
// the post-reserve barrier must immediately refuse and close the session with zero leaked active sessions or Serve loops.
func TestModelRelayDialRacesWithDisconnectAndRevoke(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	for _, mode := range []string{"disconnect", "revoke"} {
		t.Run(mode, func(t *testing.T) {
			inResolve := make(chan struct{})
			resumeResolve := make(chan struct{})

			rig := newModelRelayRig(t, func(_ context.Context, _, _ string) (ModelRelayTarget, error) {
				close(inResolve)
				<-resumeResolve
				return NewModelRelayTarget(upstream.URL, "", ""), nil
			}, nil)

			rig.machine.mu.Lock()
			peer := rig.machine.peer
			rig.machine.mu.Unlock()

			rawDial, _ := json.Marshal(nodeproto.ModelRelayDial{
				ID:            nodeproto.ModelStreamInitiatorPrefix + "race-1",
				Provider:      "race_gw",
				StreamVersion: nodeproto.ModelStreamVersion,
			})
			errCh := make(chan error, 1)
			go func() {
				ctx := context.WithValue(context.Background(), modelRelayPeerKey{}, peer)
				_, err := rig.machine.onModelRelayDial(ctx, rawDial)
				errCh <- err
			}()

			<-inResolve
			if mode == "disconnect" {
				// Simulate detach() running before reserve() inserts the new session.
				rig.machine.mu.Lock()
				rig.machine.peer = nil
				rig.machine.mu.Unlock()
				rig.devs.modelRelayCutMachine(rig.machine, "machine disconnected")
			} else {
				rig.devs.RevokeMachine(devicewire.RevokeMachineRequest{
					MachineID: "remote-1",
					Reason:    "test revoke race",
				})
			}
			close(resumeResolve)

			err := <-errCh
			var re *rpc.Error
			if !errors.As(err, &re) {
				t.Fatalf("%s race: expected rpc.Error refusal, got %v", mode, err)
			}
			wantCode := string(nodeproto.ModelRelayCodeUnavailable)
			if mode == "revoke" {
				wantCode = string(nodeproto.ModelRelayCodeForbidden)
			}
			if re.Code != wantCode {
				t.Fatalf("%s race: code = %q, want %q (err=%v)", mode, re.Code, wantCode, err)
			}
			if got := rig.devs.modelRelay.activeCount.Load(); got != 0 {
				t.Fatalf("%s race: leaked activeCount=%d, want 0", mode, got)
			}
			if got := rig.devs.modelRelay.serveCount.Load(); got != 0 {
				t.Fatalf("%s race: leaked serveCount=%d, want 0", mode, got)
			}
		})
	}
}

type countingWriter struct {
	w     io.Writer
	bytes atomic.Int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.bytes.Add(int64(n))
	return n, err
}

// trickleReader yields payload in fixed chunks spaced by delay using a timer so tests can simulate slow cross-region
// uploads whose total duration far exceeds an upstream HTTP server's ReadTimeout.
type trickleReader struct {
	data      []byte
	chunkSize int
	delay     time.Duration
	off       int
}

func (r *trickleReader) Read(p []byte) (int, error) {
	if r.off >= len(r.data) {
		return 0, io.EOF
	}
	if r.off > 0 && r.delay > 0 {
		tm := time.NewTimer(r.delay)
		<-tm.C
	}
	n := min(len(p), r.chunkSize, len(r.data)-r.off)
	copy(p[:n], r.data[r.off:r.off+n])
	r.off += n
	return n, nil
}

// Regression test for #53158: a slow-trickling large request body taking much longer than the upstream http.Server's
// strict ReadTimeout must still succeed with 200 OK because the manager buffers the full body before dialing upstream.
// Also verifies that hop-by-hop gzip compression shrinks large JSON payloads on the wire and never leaks internal headers.
func TestModelRelaySlowLargeBodyBeatsUpstreamReadTimeoutAndCompresses(t *testing.T) {
	var (
		gotBody      []byte
		gotContentL  int64
		gotHopHeader string
		gotCE        string
		readErr      error
	)
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotContentL = r.ContentLength
		gotHopHeader = r.Header.Get(nodeproto.ModelRelayBodyEncodingHeader)
		gotCE = r.Header.Get("Content-Encoding")
		gotBody, readErr = io.ReadAll(r.Body)
		if readErr != nil {
			http.Error(w, "cannot read request body: "+readErr.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"ok":true,"bytes":%d}`, len(gotBody))
	}))
	// Strict upstream ReadTimeout (150ms) — far shorter than the 450ms+ slow client upload.
	upstream.Config.ReadTimeout = 150 * time.Millisecond
	upstream.Config.ReadHeaderTimeout = 100 * time.Millisecond
	upstream.Start()
	defer upstream.Close()

	// Build a custom rig that counts raw RPC bytes crossing node -> manager so we prove gzip shrunk the wire payload.
	d := New(Options{
		ModelRelayResolve: func(_ context.Context, _, _ string) (ModelRelayTarget, error) {
			return NewModelRelayTarget(upstream.URL, "", ""), nil
		},
		Logf: func(string, ...any) {},
	})
	d.mu.Lock()
	rawMachine, _ := json.Marshal(MachineConfig{ID: "remote-slow", Name: "Remote Slow", Kind: "link"})
	d.cfg = devicewire.Config{Machines: []json.RawMessage{rawMachine}}
	d.got = true
	m := newMachine(d, MachineConfig{ID: "remote-slow", Name: "Remote Slow", Kind: "link"})
	d.entries = []*Machine{m}
	d.byID = map[string]*Machine{"remote-slow": m}
	d.mu.Unlock()

	proxy := netdiag.NewModelRelayProxy(nil)
	t.Cleanup(func() {
		_ = proxy.Close()
		d.modelRelayCutAll("test cleanup")
	})

	ctx, cancel := context.WithCancel(context.Background())
	n2mR, n2mW := io.Pipe()
	m2nR, m2nW := io.Pipe()
	n2mCounter := &countingWriter{w: n2mW}

	mgrPeer := rpc.New("mgr", m2nW)
	mgrPeer.OnRequest = func(rctx context.Context, method string, params json.RawMessage) (any, error) {
		if method == nodeproto.MethodModelRelayDial {
			rctx = context.WithValue(rctx, modelRelayPeerKey{}, mgrPeer)
		}
		return m.onRequest(rctx, method, params)
	}
	mgrPeer.OnEvent = func(event string, params json.RawMessage) {
		m.dispatchPeerEvent(mgrPeer, event, params)
	}
	nodePeer := rpc.New("node", n2mCounter)
	nodeMux := streams.New(nodePeer.Notify)
	nodePeer.OnEvent = func(event string, params json.RawMessage) {
		nodeMux.Event(event, params)
	}
	m.mu.Lock()
	m.peer = mgrPeer
	m.online = true
	m.info = proto.NodeInfo{Protocol: nodeproto.Version, Capabilities: []string{nodeproto.ModelRelay}}
	m.mu.Unlock()
	go func() { _ = mgrPeer.Serve(ctx, n2mR) }()
	go func() { _ = nodePeer.Serve(ctx, m2nR) }()
	conn := netdiag.NewModelRelayConn(nodeMux, nodePeer, func() bool { return true })
	proxy.Bind(conn)
	t.Cleanup(func() {
		proxy.Unbind(conn)
		nodeMux.CloseAll()
		cancel()
		_ = n2mW.Close()
		_ = m2nW.Close()
		d.modelRelayCutMachine(m, "test cleanup")
	})

	base := proxy.RouteURL("claude_gw")

	// Realistic ~512 KiB JSON context payload trickled over ~450ms (3x upstream ReadTimeout).
	var sb strings.Builder
	sb.WriteString(`{"model":"claude-test","messages":[`)
	for i := range 2400 {
		if i > 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb, `{"role":"user","content":"turn %04d repeated context payload for model relay compression"}`, i)
	}
	sb.WriteString(`]}`)
	payload := []byte(sb.String())

	// Use chunked streaming (unknown ContentLength) so the node streams chunks as they arrive and the manager must
	// buffer the entire slow upload before dialing upstream.
	pr, pw := io.Pipe()
	go func() {
		tr := &trickleReader{
			data:      payload,
			chunkSize: len(payload) / 10,
			delay:     50 * time.Millisecond, // 9 * 50ms = 450ms > 150ms upstream ReadTimeout
		}
		_, err := io.Copy(pw, tr)
		_ = pw.CloseWithError(err)
	}()

	req, err := http.NewRequest(http.MethodPost, base+"/v1/messages", pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.ContentLength = -1

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("slow large POST through model relay failed: %v", err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%q (upstream readErr=%v)", resp.StatusCode, respBody, readErr)
	}
	if !bytes.Equal(gotBody, payload) {
		t.Fatalf("upstream body mismatch: got %d bytes, want %d bytes", len(gotBody), len(payload))
	}
	if gotContentL != int64(len(payload)) {
		t.Fatalf("upstream ContentLength = %d, want exact %d", gotContentL, len(payload))
	}
	if gotHopHeader != "" {
		t.Fatalf("internal hop-by-hop header leaked to upstream: %q", gotHopHeader)
	}
	if gotCE != "" {
		t.Fatalf("unexpected Content-Encoding forwarded to upstream: %q", gotCE)
	}
	// Wire bytes (even after JSON+base64 wrapping on streams.Mux) must be far smaller than raw payload (at least 5x).
	wireBytes := n2mCounter.bytes.Load()
	if wireBytes >= int64(len(payload))/5 {
		t.Fatalf("expected hop-by-hop gzip to shrink wire bytes dramatically: wire=%d raw=%d", wireBytes, len(payload))
	}
	if got := d.modelRelay.bufferedBytes.Load(); got != 0 {
		t.Fatalf("global bufferedBytes did not drain to 0 after request: %d", got)
	}
}

// Verifies hop-by-hop compression edge cases:
// - client pre-compressed Content-Encoding: gzip passes through verbatim without double-compression or stripping;
// - spoofed X-Persona-Model-Relay-Encoding from a client is stripped and never reaches upstream;
// - older node (not negotiating gzip) sending plain body works identically with buffering.
func TestModelRelayPrecompressedPassthroughAndCompat(t *testing.T) {
	var (
		gotCE        string
		gotHopHeader string
		gotBody      []byte
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCE = r.Header.Get("Content-Encoding")
		gotHopHeader = r.Header.Get(nodeproto.ModelRelayBodyEncodingHeader)
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"len":%d}`, len(gotBody))
	}))
	defer upstream.Close()

	rig := newModelRelayRig(t, func(_ context.Context, _, _ string) (ModelRelayTarget, error) {
		return NewModelRelayTarget(upstream.URL, "", ""), nil
	}, nil)
	base := rig.proxy.RouteURL("compat_gw")

	// 1. Client sends pre-compressed Content-Encoding: gzip body -> must pass through byte-for-byte with header intact.
	var gzBuf bytes.Buffer
	gzw := gzip.NewWriter(&gzBuf)
	_, _ = gzw.Write(bytes.Repeat([]byte(`{"hello":"precompressed"}`), 400))
	_ = gzw.Close()
	precomp := gzBuf.Bytes()

	req, err := http.NewRequest(http.MethodPost, base+"/v1/messages", bytes.NewReader(precomp))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set(nodeproto.ModelRelayBodyEncodingHeader, "gzip") // spoofed header must be stripped
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("precompressed POST: %v", err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("precompressed status=%d, want 200", resp.StatusCode)
	}
	if gotCE != "gzip" {
		t.Fatalf("precompressed Content-Encoding = %q, want gzip", gotCE)
	}
	if gotHopHeader != "" {
		t.Fatalf("spoofed hop-by-hop header leaked to upstream: %q", gotHopHeader)
	}
	if !bytes.Equal(gotBody, precomp) {
		t.Fatalf("precompressed body altered: got %d bytes, want %d bytes", len(gotBody), len(precomp))
	}

	// 2. Older node dialing without RequestBodyEncodings receives empty AcceptedBodyEncoding.
	rawOldDial, _ := json.Marshal(nodeproto.ModelRelayDial{
		ID:            nodeproto.ModelStreamInitiatorPrefix + "old-node-1",
		Provider:      "compat_gw",
		StreamVersion: nodeproto.ModelStreamVersion,
	})
	rig.machine.mu.Lock()
	peer := rig.machine.peer
	rig.machine.mu.Unlock()
	replyAny, err := rig.machine.onModelRelayDial(context.WithValue(context.Background(), modelRelayPeerKey{}, peer), rawOldDial)
	if err != nil {
		t.Fatalf("old node dial failed: %v", err)
	}
	reply, ok := replyAny.(nodeproto.ModelRelayDialReply)
	if !ok || reply.AcceptedBodyEncoding != nodeproto.ModelRelayBodyEncodingNone {
		t.Fatalf("old node dial reply = %#v, want ModelRelayBodyEncodingNone", replyAny)
	}
	// Clean up that manually opened session.
	if sess := rig.devs.modelRelay.lookup(rig.machine, nodeproto.ModelStreamInitiatorPrefix+"old-node-1"); sess != nil {
		rig.devs.modelRelay.closeSession(sess, "cleanup")
	}

	// 3. Future node offering only unknown encodings receives ModelRelayBodyEncodingNone (never accepts unknown).
	rawFutureDial, _ := json.Marshal(nodeproto.ModelRelayDial{
		ID:                   nodeproto.ModelStreamInitiatorPrefix + "future-node-1",
		Provider:             "compat_gw",
		StreamVersion:        nodeproto.ModelStreamVersion,
		RequestBodyEncodings: []nodeproto.ModelRelayBodyEncoding{nodeproto.ModelRelayBodyEncoding("zstd"), nodeproto.ModelRelayBodyEncoding("br")},
	})
	futureReplyAny, err := rig.machine.onModelRelayDial(context.WithValue(context.Background(), modelRelayPeerKey{}, peer), rawFutureDial)
	if err != nil {
		t.Fatalf("future node dial failed: %v", err)
	}
	futureReply, ok := futureReplyAny.(nodeproto.ModelRelayDialReply)
	if !ok || futureReply.AcceptedBodyEncoding != nodeproto.ModelRelayBodyEncodingNone {
		t.Fatalf("future node dial reply = %#v, want ModelRelayBodyEncodingNone", futureReplyAny)
	}
	if sess := rig.devs.modelRelay.lookup(rig.machine, nodeproto.ModelStreamInitiatorPrefix+"future-node-1"); sess != nil {
		rig.devs.modelRelay.closeSession(sess, "cleanup")
	}

	// 4. Future node offering [unknown, gzip] still negotiates gzip cleanly.
	rawMixedDial, _ := json.Marshal(nodeproto.ModelRelayDial{
		ID:                   nodeproto.ModelStreamInitiatorPrefix + "mixed-node-1",
		Provider:             "compat_gw",
		StreamVersion:        nodeproto.ModelStreamVersion,
		RequestBodyEncodings: []nodeproto.ModelRelayBodyEncoding{nodeproto.ModelRelayBodyEncoding("zstd"), nodeproto.ModelRelayBodyEncodingGzip},
	})
	mixedReplyAny, err := rig.machine.onModelRelayDial(context.WithValue(context.Background(), modelRelayPeerKey{}, peer), rawMixedDial)
	if err != nil {
		t.Fatalf("mixed node dial failed: %v", err)
	}
	mixedReply, ok := mixedReplyAny.(nodeproto.ModelRelayDialReply)
	if !ok || mixedReply.AcceptedBodyEncoding != nodeproto.ModelRelayBodyEncodingGzip {
		t.Fatalf("mixed node dial reply = %#v, want ModelRelayBodyEncodingGzip", mixedReplyAny)
	}
	if sess := rig.devs.modelRelay.lookup(rig.machine, nodeproto.ModelStreamInitiatorPrefix+"mixed-node-1"); sess != nil {
		rig.devs.modelRelay.closeSession(sess, "cleanup")
	}
}

// Verifies that when a request body exceeds the manager's per-request buffer cap, the manager falls back seamlessly to
// streaming (prefix + remainder) without truncating bytes or leaking the hop-by-hop header, both for compressed and
// uncompressed bodies, and drains bufferedBytes back to 0.
func TestModelRelayOversizeBodyFallsBackToStreaming(t *testing.T) {
	var (
		gotBody      []byte
		gotHopHeader string
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHopHeader = r.Header.Get(nodeproto.ModelRelayBodyEncodingHeader)
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"bytes":%d}`, len(gotBody))
	}))
	defer upstream.Close()

	rig := newModelRelayRig(t, func(_ context.Context, _, _ string) (ModelRelayTarget, error) {
		return NewModelRelayTarget(upstream.URL, "", ""), nil
	}, nil)
	// Tighten per-request buffer limit to 16 KiB so a 128 KiB request forces streaming fallback.
	rig.devs.modelRelay.maxBufferPerReq = 16 << 10

	base := rig.proxy.RouteURL("oversize_gw")

	// Compressible payload (hits hop-by-hop gzip + manager streaming decompression fallback).
	payload := bytes.Repeat([]byte(`{"chunk":"oversize-streaming-fallback-data-0123456789"}`), 2600)
	req, err := http.NewRequest(http.MethodPost, base+"/v1/messages", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("oversize compressed POST: %v", err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("oversize compressed status=%d, want 200", resp.StatusCode)
	}
	if !bytes.Equal(gotBody, payload) {
		t.Fatalf("oversize compressed body mismatch: got %d, want %d", len(gotBody), len(payload))
	}
	if gotHopHeader != "" {
		t.Fatalf("hop-by-hop header leaked on fallback: %q", gotHopHeader)
	}
	if got := rig.devs.modelRelay.bufferedBytes.Load(); got != 0 {
		t.Fatalf("bufferedBytes leaked after fallback: %d", got)
	}

	// Pre-compressed payload (uncompressed hop + known ContentLength > perReqCap direct streaming fallback).
	rawBig := bytes.Repeat([]byte("Z"), 64<<10)
	req2, err := http.NewRequest(http.MethodPost, base+"/v1/raw", bytes.NewReader(rawBig))
	if err != nil {
		t.Fatal(err)
	}
	req2.Header.Set("Content-Encoding", "identity")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("oversize direct POST: %v", err)
	}
	_, _ = io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK || !bytes.Equal(gotBody, rawBig) {
		t.Fatalf("oversize direct status=%d got=%d want=%d", resp2.StatusCode, len(gotBody), len(rawBig))
	}
	if got := rig.devs.modelRelay.bufferedBytes.Load(); got != 0 {
		t.Fatalf("bufferedBytes leaked after direct fallback: %d", got)
	}
}

// Verifies that when a client aborts / disconnects mid-upload while the manager is buffering the request body,
// the manager never dials upstream and releases all buffered memory and Serve goroutines cleanly.
func TestModelRelayAbortMidUploadDoesNotDialUpstreamOrLeak(t *testing.T) {
	var upstreamHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	rig := newModelRelayRig(t, func(_ context.Context, _, _ string) (ModelRelayTarget, error) {
		return NewModelRelayTarget(upstream.URL, "", ""), nil
	}, nil)
	base := rig.proxy.RouteURL("abort_gw")

	reqCtx, cancelReq := context.WithCancel(context.Background())
	pr, pw := io.Pipe()
	firstWritten := make(chan struct{})
	go func() {
		// Write enough incompressible-length bytes (>4 KiB) to start streaming to the manager, then stall until canceled.
		_, _ = pw.Write(bytes.Repeat([]byte("x"), 16<<10))
		close(firstWritten)
		<-reqCtx.Done()
		_ = pw.CloseWithError(errors.New("client aborted mid-upload"))
	}()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, base+"/v1/messages", pr)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = -1
	// Use Content-Encoding: identity so bytes cross streams.Mux directly without waiting for gzip block flush,
	// letting us deterministically observe bufferedBytes > 0 on the manager before canceling.
	req.Header.Set("Content-Encoding", "identity")

	done := make(chan error, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		done <- err
	}()

	<-firstWritten
	// Wait until the manager has actually buffered partial request bytes before canceling mid-upload.
	eventually(t, 5*time.Second, "manager started buffering partial upload", func() bool {
		return rig.devs.modelRelay.bufferedBytes.Load() > 0
	})
	cancelReq()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected aborted upload to fail")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("aborted upload did not return promptly")
	}

	// Disconnect / unbind and wait for active sessions, Serve loops, and bufferedBytes to return to 0.
	rig.proxy.Unbind(rig.conn)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for {
		if rig.devs.modelRelay.bufferedBytes.Load() == 0 &&
			rig.devs.modelRelay.serveCount.Load() == 0 &&
			rig.devs.modelRelay.activeCount.Load() == 0 {
			break
		}
		select {
		case <-deadline.C:
			t.Fatalf("leaked resources after mid-upload abort: buffered=%d serve=%d active=%d",
				rig.devs.modelRelay.bufferedBytes.Load(),
				rig.devs.modelRelay.serveCount.Load(),
				rig.devs.modelRelay.activeCount.Load())
		case <-tick.C:
		}
	}
	if hits := upstreamHits.Load(); hits != 0 {
		t.Fatalf("upstream was dialed %d times despite mid-upload abort, want 0", hits)
	}
}

// Verifies decompression bomb protection: a hop-by-hop gzip payload whose decompressed size exceeds maxDecompressCap
// is rejected with 413 Request Entity Too Large without dialing upstream or leaking bufferedBytes.
func TestModelRelayDecompressionBombRejected(t *testing.T) {
	var upstreamHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	rig := newModelRelayRig(t, func(_ context.Context, _, _ string) (ModelRelayTarget, error) {
		return NewModelRelayTarget(upstream.URL, "", ""), nil
	}, nil)
	rig.devs.modelRelay.maxDecompressCap = 32 << 10
	base := rig.proxy.RouteURL("bomb_gw")

	// 128 KiB of zeros compresses to <1 KiB on the wire, triggering the 32 KiB decompression cap on the manager.
	payload := bytes.Repeat([]byte("0"), 128<<10)
	resp, err := http.Post(base+"/v1/messages", "application/json", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("POST bomb payload: %v", err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("decompression bomb status = %d, want 413", resp.StatusCode)
	}
	if hits := upstreamHits.Load(); hits != 0 {
		t.Fatalf("upstream was dialed %d times for decompression bomb, want 0", hits)
	}
	if got := rig.devs.modelRelay.bufferedBytes.Load(); got != 0 {
		t.Fatalf("bufferedBytes leaked after decompression bomb rejection: %d", got)
	}
}

// startModelRelayShutdownRig wires a live Devices.Run manager to a connected in-process model-relay node peer so
// shutdown tests exercise the exact Devices.Run drain -> modelRelayCutAll -> saveWarm -> links.closeAll sequence.
func startModelRelayShutdownRig(t *testing.T, drainBudget time.Duration, resolve func(context.Context, string, string) (ModelRelayTarget, error)) (*Devices, *Machine, *netdiag.ModelRelayProxy, context.CancelFunc, <-chan struct{}, func() error) {
	t.Helper()
	d := New(Options{
		ModelRelayResolve:       resolve,
		ModelRelayShutdownDrain: drainBudget,
		Logf:                    func(string, ...any) {},
	})
	d.mu.Lock()
	rawMachine, _ := json.Marshal(MachineConfig{ID: "remote-drain", Name: "Remote Drain", Kind: "link"})
	d.cfg = devicewire.Config{Machines: []json.RawMessage{rawMachine}}
	d.got = true
	m := newMachine(d, MachineConfig{ID: "remote-drain", Name: "Remote Drain", Kind: "link"})
	d.entries = []*Machine{m}
	d.byID = map[string]*Machine{"remote-drain": m}
	d.mu.Unlock()
	close(d.gotCh)

	runCtx, cancelRun := context.WithCancel(context.Background())
	runDone := make(chan struct{})
	var runErr atomic.Pointer[error]
	go func() {
		defer close(runDone)
		err := d.Run(runCtx)
		runErr.Store(&err)
	}()
	getRunErr := func() error {
		if p := runErr.Load(); p != nil {
			return *p
		}
		return nil
	}

	// Wait until Run has populated d.ctx and reached <-ctx.Done().
	eventually(t, 3*time.Second, "Devices.Run started", func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.ctx != nil
	})

	peerCtx, cancelPeer := context.WithCancel(context.Background())
	n2mR, n2mW := io.Pipe()
	m2nR, m2nW := io.Pipe()

	mgrPeer := rpc.New("mgr", m2nW)
	mgrPeer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if method == nodeproto.MethodModelRelayDial {
			ctx = context.WithValue(ctx, modelRelayPeerKey{}, mgrPeer)
		}
		return m.onRequest(ctx, method, params)
	}
	mgrPeer.OnEvent = func(event string, params json.RawMessage) {
		m.dispatchPeerEvent(mgrPeer, event, params)
	}

	nodePeer := rpc.New("node", n2mW)
	nodeMux := streams.New(nodePeer.Notify)
	nodePeer.OnEvent = func(event string, params json.RawMessage) {
		nodeMux.Event(event, params)
	}

	m.mu.Lock()
	m.peer = mgrPeer
	m.online = true
	m.info = proto.NodeInfo{
		Protocol:     nodeproto.Version,
		Capabilities: []string{nodeproto.ModelRelay},
	}
	m.mu.Unlock()

	go func() { _ = mgrPeer.Serve(peerCtx, n2mR) }()
	go func() { _ = nodePeer.Serve(peerCtx, m2nR) }()

	proxy := netdiag.NewModelRelayProxy(nil)
	conn := netdiag.NewModelRelayConn(nodeMux, nodePeer, func() bool { return true })
	proxy.Bind(conn)

	t.Cleanup(func() {
		cancelRun()
		<-runDone
		proxy.Unbind(conn)
		_ = proxy.Close()
		nodeMux.CloseAll()
		cancelPeer()
		_ = n2mW.Close()
		_ = m2nW.Close()
		_ = n2mR.Close()
		_ = m2nR.Close()
	})

	return d, m, proxy, cancelRun, runDone, getRunErr
}

// Regression test (#53367): during Devices.Run shutdown, an in-flight SSE Model Relay stream finishes cleanly within
// the bounded drain window without abort/EOF while new model.relay.dial calls are immediately refused with unavailable.
func TestModelRelayShutdownDrainAllowsInFlightStreamAndRejectsNewDial(t *testing.T) {
	firstChunk := make(chan struct{})
	releaseTail := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flusher", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "data: chunk-1\n\n")
		flusher.Flush()
		close(firstChunk)
		select {
		case <-releaseTail:
		case <-r.Context().Done():
			return
		}
		_, _ = fmt.Fprint(w, "data: chunk-2\n\n")
		flusher.Flush()
	}))
	defer upstream.Close()

	d, m, proxy, cancelRun, runDone, runErr := startModelRelayShutdownRig(t, 3*time.Second, func(_ context.Context, _, _ string) (ModelRelayTarget, error) {
		return NewModelRelayTarget(upstream.URL, "", ""), nil
	})
	base := proxy.RouteURL("drain_sse_gw")

	type streamResult struct {
		status int
		body   string
		err    error
	}
	resCh := make(chan streamResult, 1)
	go func() {
		resp, err := http.Post(base+"/v1/messages", "application/json", strings.NewReader(`{"stream":true}`))
		if err != nil {
			resCh <- streamResult{err: err}
			return
		}
		defer resp.Body.Close()
		raw, rerr := io.ReadAll(resp.Body)
		resCh <- streamResult{status: resp.StatusCode, body: string(raw), err: rerr}
	}()

	select {
	case <-firstChunk:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for SSE first chunk")
	}
	if got := d.modelRelay.activeCount.Load(); got != 1 {
		t.Fatalf("activeCount before shutdown = %d, want 1", got)
	}

	// Trigger manager shutdown; Run must set stopping=true and wait inside modelRelayDrain rather than cutting immediately.
	cancelRun()
	eventually(t, 2*time.Second, "manager stopping flag set", d.stopping.Load)

	// New model.relay.dial during the drain window must be refused immediately with unavailable.
	rawNewDial, _ := json.Marshal(nodeproto.ModelRelayDial{
		ID:            nodeproto.ModelStreamInitiatorPrefix + "during-drain",
		Provider:      "drain_sse_gw",
		StreamVersion: nodeproto.ModelStreamVersion,
	})
	_, dialErr := m.onModelRelayDial(context.Background(), rawNewDial)
	var re *rpc.Error
	if !errors.As(dialErr, &re) || re.Code != string(nodeproto.ModelRelayCodeUnavailable) {
		t.Fatalf("new dial during shutdown drain = %v, want rpc error code %q", dialErr, nodeproto.ModelRelayCodeUnavailable)
	}

	// Run must still be draining while the SSE response has not finished.
	select {
	case <-runDone:
		t.Fatalf("Devices.Run exited before active SSE stream drained: %v", runErr())
	case <-time.After(50 * time.Millisecond):
	}

	// Release the SSE tail; client must receive the complete body with zero EOF/abort and Run must exit promptly.
	releaseAt := time.Now()
	close(releaseTail)

	res := <-resCh
	if res.err != nil {
		t.Fatalf("in-flight SSE stream failed during shutdown drain: %v", res.err)
	}
	if res.status != http.StatusOK {
		t.Fatalf("in-flight SSE status = %d, want 200", res.status)
	}
	if !strings.Contains(res.body, "chunk-1") || !strings.Contains(res.body, "chunk-2") {
		t.Fatalf("in-flight SSE body = %q, want both chunk-1 and chunk-2", res.body)
	}

	select {
	case <-runDone:
		if err := runErr(); !errors.Is(err, context.Canceled) {
			t.Fatalf("Devices.Run returned %v, want context.Canceled", err)
		}
		if elapsed := time.Since(releaseAt); elapsed > 2*time.Second {
			t.Fatalf("Devices.Run took too long after stream drained: %s", elapsed)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Devices.Run did not exit after active SSE stream finished")
	}

	if got := d.modelRelay.activeCount.Load(); got != 0 {
		t.Fatalf("activeCount after shutdown = %d, want 0", got)
	}
	eventually(t, 2*time.Second, "serveCount zero after shutdown", func() bool {
		return d.modelRelay.serveCount.Load() == 0
	})
}

// Regression test (#53367): when a Model Relay stream remains stuck beyond the shutdown drain budget, Devices.Run
// forcibly cuts it via modelRelayCutAll so manager shutdown stays bounded.
func TestModelRelayShutdownDrainTimeoutCutsStuckStream(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "data: open\n\n")
		flusher.Flush()
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer upstream.Close()

	const drainBudget = 120 * time.Millisecond
	d, _, proxy, cancelRun, runDone, runErr := startModelRelayShutdownRig(t, drainBudget, func(_ context.Context, _, _ string) (ModelRelayTarget, error) {
		return NewModelRelayTarget(upstream.URL, "", ""), nil
	})
	base := proxy.RouteURL("stuck_gw")

	reqDone := make(chan error, 1)
	go func() {
		resp, err := http.Get(base + "/v1/messages")
		if err != nil {
			reqDone <- err
			return
		}
		defer resp.Body.Close()
		_, err = io.ReadAll(resp.Body)
		reqDone <- err
	}()

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for stuck stream start")
	}

	begin := time.Now()
	cancelRun()
	select {
	case <-runDone:
		if err := runErr(); !errors.Is(err, context.Canceled) {
			t.Fatalf("Devices.Run err = %v, want context.Canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Devices.Run hung past shutdown drain timeout")
	}
	elapsed := time.Since(begin)
	if elapsed < 90*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("Devices.Run shutdown elapsed = %s, want around %s drain budget", elapsed, drainBudget)
	}
	if got := d.modelRelay.activeCount.Load(); got != 0 {
		t.Fatalf("activeCount after timeout cut = %d, want 0", got)
	}
	select {
	case <-reqDone:
	case <-time.After(3 * time.Second):
		t.Fatal("client request did not terminate after modelRelayCutAll")
	}
	eventually(t, 2*time.Second, "serveCount zero after timeout cut", func() bool {
		return d.modelRelay.serveCount.Load() == 0
	})
}

// Regression test (#53367): when no Model Relay streams are active, manager shutdown drain returns immediately with
// zero added latency.
func TestModelRelayShutdownDrainZeroDelayWhenIdle(t *testing.T) {
	d, _, _, cancelRun, runDone, runErr := startModelRelayShutdownRig(t, 5*time.Second, nil)

	if got := d.modelRelay.activeCount.Load(); got != 0 {
		t.Fatalf("initial activeCount = %d, want 0", got)
	}

	// Direct unit check on modelRelayHost.drain with an already-idle host.
	directStart := time.Now()
	if err := d.modelRelay.drain(context.Background()); err != nil {
		t.Fatalf("idle drain returned error: %v", err)
	}
	if elapsed := time.Since(directStart); elapsed > 50*time.Millisecond {
		t.Fatalf("idle modelRelay.drain took %s, want immediate return", elapsed)
	}

	// End-to-end Devices.Run shutdown with a 5s drain budget must not wait anywhere near 5s when idle.
	begin := time.Now()
	cancelRun()
	select {
	case <-runDone:
		if err := runErr(); !errors.Is(err, context.Canceled) {
			t.Fatalf("Devices.Run err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("idle Devices.Run shutdown waited unexpectedly")
	}
	if elapsed := time.Since(begin); elapsed > time.Second {
		t.Fatalf("idle Devices.Run shutdown took %s with 5s drain budget, want near-zero wait", elapsed)
	}
}

// Regression test (#53367): when one stream remains stuck until the shutdown drain deadline expires, another stream
// that completed before the deadline must still have its terminal mux frame and bulk notes flushed cleanly without
// being truncated.
func TestModelRelayShutdownDrainFlushesCompletedStreamWhenAnotherStalls(t *testing.T) {
	fastStarted := make(chan struct{})
	fastRelease := make(chan struct{})
	stuckStarted := make(chan struct{})
	stuckRelease := make(chan struct{})
	defer close(stuckRelease)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		switch r.URL.Path {
		case "/v1/fast":
			_, _ = fmt.Fprint(w, "data: fast-1\n\n")
			flusher.Flush()
			close(fastStarted)
			select {
			case <-fastRelease:
			case <-r.Context().Done():
				return
			}
			_, _ = fmt.Fprint(w, "data: fast-2\n\n")
			flusher.Flush()
		case "/v1/stuck":
			_, _ = fmt.Fprint(w, "data: stuck-open\n\n")
			flusher.Flush()
			close(stuckStarted)
			select {
			case <-stuckRelease:
			case <-r.Context().Done():
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	d, _, proxy, cancelRun, runDone, runErr := startModelRelayShutdownRig(t, 250*time.Millisecond, func(_ context.Context, _, _ string) (ModelRelayTarget, error) {
		return NewModelRelayTarget(upstream.URL, "", ""), nil
	})
	base := proxy.RouteURL("partial_flush_gw")

	type streamResult struct {
		status int
		body   string
		err    error
	}
	fastCh := make(chan streamResult, 1)
	go func() {
		resp, err := http.Get(base + "/v1/fast")
		if err != nil {
			fastCh <- streamResult{err: err}
			return
		}
		defer resp.Body.Close()
		raw, rerr := io.ReadAll(resp.Body)
		fastCh <- streamResult{status: resp.StatusCode, body: string(raw), err: rerr}
	}()

	stuckDone := make(chan error, 1)
	go func() {
		resp, err := http.Get(base + "/v1/stuck")
		if err != nil {
			stuckDone <- err
			return
		}
		defer resp.Body.Close()
		_, err = io.ReadAll(resp.Body)
		stuckDone <- err
	}()

	for _, ch := range []chan struct{}{fastStarted, stuckStarted} {
		select {
		case <-ch:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for fast and stuck streams to start")
		}
	}
	if got := d.modelRelay.activeCount.Load(); got != 2 {
		t.Fatalf("activeCount before shutdown = %d, want 2", got)
	}

	// Start manager shutdown; release the fast stream mid-drain while leaving the stuck stream open past deadline.
	cancelRun()
	eventually(t, 2*time.Second, "manager stopping flag set", d.stopping.Load)
	close(fastRelease)

	fastRes := <-fastCh
	if fastRes.err != nil {
		t.Fatalf("completed stream failed during partial shutdown drain: %v", fastRes.err)
	}
	if fastRes.status != http.StatusOK {
		t.Fatalf("completed stream status = %d, want 200", fastRes.status)
	}
	if !strings.Contains(fastRes.body, "fast-1") || !strings.Contains(fastRes.body, "fast-2") {
		t.Fatalf("completed stream body = %q, want both fast-1 and fast-2", fastRes.body)
	}

	select {
	case <-runDone:
		if err := runErr(); !errors.Is(err, context.Canceled) {
			t.Fatalf("Devices.Run err = %v, want context.Canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Devices.Run hung past partial drain deadline")
	}
	select {
	case <-stuckDone:
	case <-time.After(3 * time.Second):
		t.Fatal("stuck stream did not terminate after deadline cut")
	}
	if got := d.modelRelay.activeCount.Load(); got != 0 {
		t.Fatalf("activeCount after partial shutdown = %d, want 0", got)
	}
	eventually(t, 2*time.Second, "serveCount zero after partial shutdown", func() bool {
		return d.modelRelay.serveCount.Load() == 0
	})
}

// Regression test (#53367): when a session is released right before modelRelayDrain snapshots active sessions
// (between closeRelay -> release and the mux read pump enqueueing its final EventEOF onto bulkNotes), modelRelayDrain
// must still wait for that pending tail's terminalQueued barrier and flush bulkNotes before returning.
func TestModelRelayDrainFlushesReleasedPendingTailAndQueuedBulkNotes(t *testing.T) {
	d := New(Options{Logf: func(string, ...any) {}})
	m := newMachine(d, MachineConfig{ID: "slow-tail-node", Name: "Slow Tail Node", Kind: "link"})
	d.mu.Lock()
	d.entries = []*Machine{m}
	d.mu.Unlock()

	_, cancel := context.WithCancel(context.Background())
	defer cancel()
	sess, code, msg := d.modelRelay.reserve(m, nodeproto.ModelStreamInitiatorPrefix+"tail-1", "gw", nil, cancel)
	if code != "" {
		t.Fatalf("reserve failed: %s %s", code, msg)
	}

	// Simulate closeRelay releasing the session before the mux reader enqueues the final EOF frame.
	d.modelRelay.release(sess)
	if got := d.modelRelay.activeCount.Load(); got != 0 {
		t.Fatalf("activeCount after release = %d, want 0", got)
	}

	// Hold m.bulkNotes.idle open to simulate a slow link still writing queued bulk notes.
	bulkIdle := make(chan struct{})
	m.bulkNotes.mu.Lock()
	m.bulkNotes.writing = true
	m.bulkNotes.idle = bulkIdle
	m.bulkNotes.mu.Unlock()

	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		dctx, dcancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer dcancel()
		d.modelRelayDrain(dctx)
	}()

	// Drain must stay blocked waiting for the released session's terminalQueued barrier.
	select {
	case <-drainDone:
		t.Fatal("modelRelayDrain returned before released session enqueued its terminal frame")
	case <-time.After(40 * time.Millisecond):
	}

	// Once terminalQueued is signaled, drain must still wait for m.bulkNotes to flush.
	sess.markTerminalQueued()
	select {
	case <-drainDone:
		t.Fatal("modelRelayDrain returned before bulkNotes finished flushing")
	case <-time.After(40 * time.Millisecond):
	}

	// Completing the bulkNotes write unblocks modelRelayDrain immediately.
	m.bulkNotes.mu.Lock()
	m.bulkNotes.writing = false
	close(bulkIdle)
	m.bulkNotes.idle = nil
	m.bulkNotes.mu.Unlock()

	select {
	case <-drainDone:
	case <-time.After(2 * time.Second):
		t.Fatal("modelRelayDrain did not return after bulkNotes flushed")
	}

	// Second case: session already marked terminalQueued before snapshot, but bulkNotes is still draining on a slow link.
	bulkIdle2 := make(chan struct{})
	m.bulkNotes.mu.Lock()
	m.bulkNotes.writing = true
	m.bulkNotes.idle = bulkIdle2
	m.bulkNotes.mu.Unlock()

	drainDone2 := make(chan struct{})
	go func() {
		defer close(drainDone2)
		dctx, dcancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer dcancel()
		d.modelRelayDrain(dctx)
	}()

	select {
	case <-drainDone2:
		t.Fatal("modelRelayDrain returned before pre-queued bulkNotes flushed")
	case <-time.After(40 * time.Millisecond):
	}

	m.bulkNotes.mu.Lock()
	m.bulkNotes.writing = false
	close(bulkIdle2)
	m.bulkNotes.idle = nil
	m.bulkNotes.mu.Unlock()

	select {
	case <-drainDone2:
	case <-time.After(2 * time.Second):
		t.Fatal("modelRelayDrain did not return after pre-queued bulkNotes flushed")
	}
}

// Regression test (#53367): concurrent release() and markTerminalQueued() must never leak sessions into
// modelRelayHost.pendingTails regardless of interleaving, and snapshotDrain() must never observe an already-completed
// session stuck in pendingTails once both calls finish.
func TestModelRelayReleaseAndMarkTerminalQueuedConcurrentNoLeak(t *testing.T) {
	var h modelRelayHost
	m := &Machine{cfg: MachineConfig{ID: "race-node", Name: "Race Node"}}

	const iterations = 2000
	for i := range iterations {
		_, cancel := context.WithCancel(context.Background())
		id := fmt.Sprintf("%srace-%d", nodeproto.ModelStreamInitiatorPrefix, i)
		sess, code, msg := h.reserve(m, id, "gw", nil, cancel)
		if code != "" {
			cancel()
			t.Fatalf("reserve %d failed: %s %s", i, code, msg)
		}

		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			<-start
			h.release(sess)
		}()
		go func() {
			defer wg.Done()
			<-start
			sess.markTerminalQueued()
		}()
		go func() {
			defer wg.Done()
			<-start
			_, _ = h.snapshotDrain()
		}()
		close(start)
		wg.Wait()
		cancel()

		if !sess.waitTerminalQueued(context.Background()) {
			t.Fatalf("iteration %d: terminalQueued was not closed", i)
		}
	}

	h.mu.Lock()
	gotActive := len(h.active)
	gotPending := len(h.pendingTails)
	gotIdleNil := h.idle == nil
	h.mu.Unlock()
	if gotActive != 0 || gotPending != 0 || !gotIdleNil {
		t.Fatalf("post-race host state: active=%d pendingTails=%d idleNil=%v, want active=0 pendingTails=0 idleNil=true",
			gotActive, gotPending, gotIdleNil)
	}
}

// Property test (#53367, REVIEW.md / server/REVIEW.md): verifies modelRelayHost reserve/release/closeSession/drain
// and modelRelaySession beginShutdown/setShutdown/terminalQueued invariants across arbitrary interleavings of
// concurrent dials, releases, pending tail completions, shutdown handshakes, cuts, and drain timeouts/cancellations.
func TestModelRelayDrainProtocolRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var h modelRelayHost
		numMachines := rapid.IntRange(1, 3).Draw(rt, "num_machines")
		machines := make([]*Machine, numMachines)
		for i := range machines {
			machines[i] = &Machine{cfg: MachineConfig{ID: fmt.Sprintf("m-%d", i), Name: fmt.Sprintf("M%d", i)}}
		}

		type tracked struct {
			sess         *modelRelaySession
			machineIdx   int
			shutdownRuns *atomic.Int32
		}
		var live []*tracked
		var pending []*tracked
		expectedPerMachine := make([]int, numMachines)
		nextID := 0

		checkInvariants := func() {
			h.mu.Lock()
			gotActive := len(h.active)
			gotPending := len(h.pendingTails)
			gotIdleNil := h.idle == nil
			gotPerMachine := make(map[*Machine]int, len(h.perMachine))
			for m, n := range h.perMachine {
				gotPerMachine[m] = n
			}
			h.mu.Unlock()

			if gotActive != len(live) {
				rt.Fatalf("len(active) = %d, want %d", gotActive, len(live))
			}
			if gotPending != len(pending) {
				rt.Fatalf("len(pendingTails) = %d, want %d", gotPending, len(pending))
			}
			if int(h.activeCount.Load()) != len(live) {
				rt.Fatalf("activeCount = %d, want %d", h.activeCount.Load(), len(live))
			}
			if len(live) == 0 && !gotIdleNil {
				rt.Fatal("idle channel must be nil when no streams are active")
			}
			if len(live) > 0 && gotIdleNil {
				rt.Fatal("idle channel must be non-nil while streams are active")
			}
			for i, m := range machines {
				if gotPerMachine[m] != expectedPerMachine[i] {
					rt.Fatalf("perMachine[%d] = %d, want %d", i, gotPerMachine[m], expectedPerMachine[i])
				}
			}
			snapActive, snapPending := h.snapshotDrain()
			if len(snapActive) != len(live) || len(snapPending) != len(pending) {
				rt.Fatalf("snapshotDrain = (%d, %d), want (%d, %d)", len(snapActive), len(snapPending), len(live), len(pending))
			}
		}

		steps := rapid.IntRange(5, 40).Draw(rt, "steps")
		for step := range steps {
			op := rapid.SampledFrom([]string{
				"reserve",
				"release_before_terminal",
				"release_after_terminal",
				"complete_pending_tail",
				"close_session",
				"shutdown_handshake",
				"drain_now",
				"drain_concurrent_release",
			}).Draw(rt, fmt.Sprintf("op_%d", step))

			switch op {
			case "reserve":
				mIdx := rapid.IntRange(0, numMachines-1).Draw(rt, fmt.Sprintf("m_%d", step))
				nextID++
				id := fmt.Sprintf("%srapid-%d", nodeproto.ModelStreamInitiatorPrefix, nextID)
				_, cancel := context.WithCancel(context.Background())
				sess, code, _ := h.reserve(machines[mIdx], id, "gw", nil, cancel)
				if code != "" {
					cancel()
					rt.Fatalf("unexpected reserve refusal %q", code)
				}
				runs := &atomic.Int32{}
				setBefore := rapid.Bool().Draw(rt, fmt.Sprintf("set_before_%d", step))
				if setBefore {
					sess.setShutdown(func(context.Context) error {
						runs.Add(1)
						return nil
					})
				}
				live = append(live, &tracked{sess: sess, machineIdx: mIdx, shutdownRuns: runs})
				expectedPerMachine[mIdx]++

			case "release_before_terminal":
				if len(live) == 0 {
					continue
				}
				idx := rapid.IntRange(0, len(live)-1).Draw(rt, fmt.Sprintf("rel_pre_%d", step))
				tr := live[idx]
				h.release(tr.sess)
				// Idempotent double release must not corrupt counts or panic.
				h.release(tr.sess)
				live = append(live[:idx], live[idx+1:]...)
				expectedPerMachine[tr.machineIdx]--
				pending = append(pending, tr)

			case "release_after_terminal":
				if len(live) == 0 {
					continue
				}
				idx := rapid.IntRange(0, len(live)-1).Draw(rt, fmt.Sprintf("rel_post_%d", step))
				tr := live[idx]
				tr.sess.markTerminalQueued()
				tr.sess.markTerminalQueued()
				h.release(tr.sess)
				h.release(tr.sess)
				live = append(live[:idx], live[idx+1:]...)
				expectedPerMachine[tr.machineIdx]--

			case "complete_pending_tail":
				if len(pending) == 0 {
					continue
				}
				idx := rapid.IntRange(0, len(pending)-1).Draw(rt, fmt.Sprintf("tail_%d", step))
				tr := pending[idx]
				tr.sess.markTerminalQueued()
				tr.sess.markTerminalQueued()
				pending = append(pending[:idx], pending[idx+1:]...)

			case "close_session":
				if len(live) == 0 {
					continue
				}
				idx := rapid.IntRange(0, len(live)-1).Draw(rt, fmt.Sprintf("cut_%d", step))
				tr := live[idx]
				h.closeSession(tr.sess, "cut")
				// Idempotent double closeSession must not panic or underflow.
				h.closeSession(tr.sess, "cut-again")
				if !tr.sess.waitTerminalQueued(context.Background()) {
					rt.Fatal("closeSession did not close terminalQueued")
				}
				live = append(live[:idx], live[idx+1:]...)
				expectedPerMachine[tr.machineIdx]--

			case "shutdown_handshake":
				if len(live) == 0 {
					continue
				}
				idx := rapid.IntRange(0, len(live)-1).Draw(rt, fmt.Sprintf("sd_%d", step))
				tr := live[idx]
				// Exercise both beginShutdown-before-setShutdown and repeated beginShutdown calls: callback runs at most once.
				var wg sync.WaitGroup
				wg.Add(2)
				go func() {
					defer wg.Done()
					tr.sess.beginShutdown(context.Background())
				}()
				go func() {
					defer wg.Done()
					tr.sess.beginShutdown(context.Background())
				}()
				wg.Wait()
				tr.sess.mu.Lock()
				hasFn := tr.sess.shutdown != nil
				tr.sess.mu.Unlock()
				if !hasFn {
					done := make(chan struct{})
					tr.sess.setShutdown(func(context.Context) error {
						tr.shutdownRuns.Add(1)
						close(done)
						return nil
					})
					select {
					case <-done:
					case <-time.After(time.Second):
						rt.Fatal("late setShutdown did not trigger queued shutdownCtx")
					}
				}
				if got := tr.shutdownRuns.Load(); got != 1 {
					rt.Fatalf("shutdown callback ran %d times, want 1", got)
				}

			case "drain_now":
				if len(live) == 0 {
					if err := h.drain(context.Background()); err != nil {
						rt.Fatalf("idle drain returned error: %v", err)
					}
				} else {
					cctx, cancel := context.WithCancel(context.Background())
					cancel()
					if err := h.drain(cctx); !errors.Is(err, context.Canceled) {
						rt.Fatalf("canceled active drain = %v, want context.Canceled", err)
					}
				}

			case "drain_concurrent_release":
				if len(live) == 0 {
					continue
				}
				drainDone := make(chan error, 1)
				go func() {
					dctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
					defer cancel()
					drainDone <- h.drain(dctx)
				}()
				var relWG sync.WaitGroup
				for _, tr := range live {
					relWG.Add(1)
					go func(tr *tracked) {
						defer relWG.Done()
						h.release(tr.sess)
						tr.sess.markTerminalQueued()
					}(tr)
				}
				relWG.Wait()
				live = nil
				clear(expectedPerMachine)
				select {
				case err := <-drainDone:
					if err != nil {
						rt.Fatalf("concurrent drain after releasing all streams failed: %v", err)
					}
				case <-time.After(2 * time.Second):
					rt.Fatal("concurrent drain deadlocked after releasing all streams")
				}
			}

			checkInvariants()
		}

		// Clean up any remaining active sessions and pending tails at the end of the trace and verify idle drain returns nil.
		for _, tr := range live {
			h.closeSession(tr.sess, "end")
		}
		live = nil
		for _, tr := range pending {
			tr.sess.markTerminalQueued()
		}
		pending = nil
		clear(expectedPerMachine)
		checkInvariants()
		if err := h.drain(context.Background()); err != nil {
			rt.Fatalf("final idle drain failed: %v", err)
		}
	})
}
