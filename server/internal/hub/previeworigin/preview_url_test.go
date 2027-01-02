package previeworigin_test

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/hub/previeworigin"
	"github.com/nwverse/persona/server/internal/netaddr"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/preview"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/streams"
)

type urlAudit struct {
	mid    string
	action string
	detail map[string]any
}

func urlTestMux(t *testing.T, caps []string, full bool, audits *[]urlAudit) *http.ServeMux {
	t.Helper()
	info := previeworigin.NodeInfo{Protocol: 1, Version: "test", Capabilities: caps}
	deps := previeworigin.Deps{
		WithMachine: func(next func(http.ResponseWriter, *http.Request, previeworigin.Machine)) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				next(w, r, previeworigin.Machine{
					ConfigName:  "box",
					Name:        func() string { return "Box" },
					Info:        func() previeworigin.NodeInfo { return info },
					PortStreams: func() *streams.Mux { return nil },
				})
			}
		},
		Grant:           func(http.ResponseWriter, *http.Request) {},
		Full:            func(*http.Request) bool { return full },
		UserDeviceWrite: func(*http.Request) bool { return full },
		TrackRelayed:    func(r *http.Request) (*http.Request, func()) { return r, func() {} },
		CallErr: func(w http.ResponseWriter, _ *http.Request, err error) {
			http.Error(w, err.Error(), http.StatusBadGateway)
		},
		StreamID:   func() string { return "v1" },
		MaxStreams: 8,
		Audit: func(_ *http.Request, mid, action string, raw []byte) {
			var detail map[string]any
			_ = json.Unmarshal(raw, &detail)
			*audits = append(*audits, urlAudit{mid, action, detail})
		},
	}
	mux := http.NewServeMux()
	previeworigin.RegisterRoutes(mux, deps)
	return mux
}

func TestPreviewURLPolicyAndAudit(t *testing.T) {
	cases := []struct {
		name   string
		query  string
		status int
		code   string
		audit  string
		host   string
	}{
		{"metadata", "url=" + url.QueryEscape("http://169.254.169.254/latest/meta-data/?secret=abc#frag"), http.StatusForbidden, "link_metadata_blocked", "metadata_blocked", "169.254.169.254"},
		{"metadata with allowance", "url=" + url.QueryEscape("http://100.100.100.200/latest/meta-data/") + "&allow_private_network=1", http.StatusForbidden, "link_metadata_blocked", "metadata_blocked", "100.100.100.200"},
		{"private no allowance", "url=" + url.QueryEscape("http://10.0.0.5/secret/path?token=x"), http.StatusForbidden, "link_private_network_blocked", "private_blocked", "10.0.0.5"},
		{"metadata hostname", "url=" + url.QueryEscape("http://metadata.google.internal/computeMetadata/v1/"), http.StatusForbidden, "link_metadata_blocked", "metadata_blocked", "metadata.google.internal"},
		{"unsafe scheme", "url=" + url.QueryEscape("file:///etc/passwd"), http.StatusBadRequest, "link_url_invalid", "invalid_url", ""},
		{"javascript scheme", "url=" + url.QueryEscape("javascript:alert(1)"), http.StatusBadRequest, "link_url_invalid", "invalid_url", ""},
		{"userinfo", "url=" + url.QueryEscape("https://user:pass@example.com/secret"), http.StatusBadRequest, "link_url_invalid", "invalid_url", ""},
		{"port and url", "port=5173&url=" + url.QueryEscape("https://example.com/"), http.StatusBadRequest, "bad_request", "invalid_request", ""},
		{"path and url", "path=/x&url=" + url.QueryEscape("https://example.com/"), http.StatusBadRequest, "bad_request", "invalid_request", ""},
		{"bad allowance", "url=" + url.QueryEscape("https://example.com/") + "&allow_private_network=yes", http.StatusBadRequest, "bad_request", "invalid_request", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var audits []urlAudit
			mux := urlTestMux(t, []string{nodeproto.Preview, nodeproto.PreviewURL}, true, &audits)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/machines/m1/preview/connect?"+tc.query, nil))
			if rec.Code != tc.status {
				t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tc.code) {
				t.Fatalf("body %s missing code %s", rec.Body.String(), tc.code)
			}
			if len(audits) != 1 || audits[0].action != "preview_url_blocked" || audits[0].mid != "m1" || audits[0].detail["outcome"] != tc.audit {
				t.Fatalf("audits = %+v", audits)
			}
			if tc.audit != "invalid_request" && audits[0].detail["reason"] != tc.audit {
				t.Fatalf("reason = %v, want %q: %+v", audits[0].detail["reason"], tc.audit, audits[0].detail)
			}
			if tc.host != "" {
				if audits[0].detail["host"] != tc.host || audits[0].detail["scheme"] == nil {
					t.Fatalf("host detail = %+v, want host %q and scheme", audits[0].detail, tc.host)
				}
			} else if _, ok := audits[0].detail["host"]; ok {
				t.Fatalf("unexpected host in %+v", audits[0].detail)
			}
			raw := ""
			for _, v := range audits[0].detail {
				if s, ok := v.(string); ok {
					raw += s + " "
				}
			}
			for _, secret := range []string{"secret", "token", "frag", "pass", "/etc/passwd", "computeMetadata"} {
				if strings.Contains(raw, secret) {
					t.Fatalf("audit leaked %q: %+v", secret, audits[0].detail)
				}
			}
		})
	}
}

func TestPreviewURLRefusals(t *testing.T) {
	// A read-only device is refused before any URL policy work.
	var audits []urlAudit
	mux := urlTestMux(t, []string{nodeproto.Preview, nodeproto.PreviewURL}, false, &audits)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/machines/m1/preview/connect?url="+url.QueryEscape("https://example.com/"), nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("read-only device: %d", rec.Code)
	}

	// A node without preview_url_v1 answers node_outdated.
	audits = nil
	mux = urlTestMux(t, []string{nodeproto.Preview}, true, &audits)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/machines/m1/preview/connect?url="+url.QueryEscape("https://93.184.216.34/"), nil))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "node_outdated") {
		t.Fatalf("old node: %d %s", rec.Code, rec.Body.String())
	}
	if len(audits) != 1 || audits[0].detail["outcome"] != "node_outdated" || audits[0].detail["host"] != "93.184.216.34" {
		t.Fatalf("old node audit: %+v", audits)
	}
}

// A preview.open failure after the upgrade writes the same host-only audit detail as the opened row: scheme, host
// and optional port plus outcome error and node code, never path, query, fragment or userinfo.
func TestPreviewURLFailureAuditCarriesHostOnly(t *testing.T) {
	var audits []urlAudit
	info := previeworigin.NodeInfo{Protocol: 1, Version: "test", Capabilities: []string{nodeproto.Preview, nodeproto.PreviewURL}}
	streamMux := streams.New(func(string, any) error { return nil })
	machine := previeworigin.Machine{
		ConfigName:  "box",
		Name:        func() string { return "Box" },
		Info:        func() previeworigin.NodeInfo { return info },
		PortStreams: func() *streams.Mux { return streamMux },
		Call: func(context.Context, string, any, any) error {
			return &rpc.Error{Code: "browser_failed", Message: "could not open a tab"}
		},
	}
	deps := previeworigin.Deps{
		WithMachine: func(next func(http.ResponseWriter, *http.Request, previeworigin.Machine)) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) { next(w, r, machine) }
		},
		Grant:           func(http.ResponseWriter, *http.Request) {},
		Full:            func(*http.Request) bool { return true },
		UserDeviceWrite: func(*http.Request) bool { return true },
		TrackRelayed:    func(r *http.Request) (*http.Request, func()) { return r, func() {} },
		CallErr: func(w http.ResponseWriter, _ *http.Request, err error) {
			http.Error(w, err.Error(), http.StatusBadGateway)
		},
		StreamID:   func() string { return "v1" },
		MaxStreams: 8,
		Audit: func(_ *http.Request, mid, action string, raw []byte) {
			var detail map[string]any
			_ = json.Unmarshal(raw, &detail)
			audits = append(audits, urlAudit{mid, action, detail})
		},
	}
	mux := http.NewServeMux()
	previeworigin.RegisterRoutes(mux, deps)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	raw := "https://93.184.216.34:8443/secret/path?token=xyz#frag"
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/v1/machines/m1/preview/connect?url=" + url.QueryEscape(raw) + "&w=800&h=600"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	_, msg, err := c.Read(ctx)
	c.CloseNow()
	if err != nil {
		t.Fatalf("read error frame: %v", err)
	}
	var frame map[string]any
	if err := json.Unmarshal(msg, &frame); err != nil || frame["t"] != "error" || frame["code"] != "browser_failed" {
		t.Fatalf("error frame = %s (%v)", msg, err)
	}

	var failed *urlAudit
	for i := range audits {
		if audits[i].action == "preview_url_failed" {
			failed = &audits[i]
		}
	}
	if failed == nil {
		t.Fatalf("audits = %+v", audits)
	}
	d := failed.detail
	if failed.mid != "m1" || d["outcome"] != "error" || d["private_network"] != false || d["node_code"] != "browser_failed" ||
		d["scheme"] != "https" || d["host"] != "93.184.216.34" || d["port"] != "8443" {
		t.Fatalf("failure audit = %+v", *failed)
	}
	for _, v := range d {
		s, ok := v.(string)
		if !ok {
			continue
		}
		for _, secret := range []string{"secret", "token", "xyz", "frag", "/path", "93.184.216.34:8443"} {
			if strings.Contains(s, secret) {
				t.Fatalf("failure audit leaked %q: %+v", secret, d)
			}
		}
	}
}

// TestPreviewConnectURLMode exercises previewConnect's url mode through the real route handler: the node receives the
// URL mode parameters, the policy blocks unsafe targets before any node call, and port/path mode keeps its old shape.
func TestPreviewConnectURLMode(t *testing.T) {
	info := previeworigin.NodeInfo{Protocol: 1, Version: "test", Capabilities: []string{nodeproto.Preview, nodeproto.PreviewURL}}
	calls := make(chan map[string]any, 4)
	var streamID atomic.Int32
	streamMux := streams.New(func(string, any) error { return nil })
	machine := previeworigin.Machine{
		ConfigName:  "box",
		Name:        func() string { return "Box" },
		Info:        func() previeworigin.NodeInfo { return info },
		PortStreams: func() *streams.Mux { return streamMux },
		Call: func(_ context.Context, method string, params any, _ any) error {
			if method == "preview.open" {
				if m, ok := params.(map[string]any); ok {
					calls <- m
				}
			}
			return nil
		},
	}
	deps := previeworigin.Deps{
		WithMachine: func(next func(http.ResponseWriter, *http.Request, previeworigin.Machine)) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) { next(w, r, machine) }
		},
		Grant:           func(http.ResponseWriter, *http.Request) {},
		Full:            func(*http.Request) bool { return true },
		UserDeviceWrite: func(*http.Request) bool { return true },
		TrackRelayed:    func(r *http.Request) (*http.Request, func()) { return r, func() {} },
		CallErr: func(w http.ResponseWriter, _ *http.Request, err error) {
			http.Error(w, err.Error(), http.StatusBadGateway)
		},
		StreamID:   func() string { return "v" + strconv.Itoa(int(streamID.Add(1))) },
		MaxStreams: 8,
	}
	api := http.NewServeMux()
	previeworigin.RegisterRoutes(api, deps)
	srv := httptest.NewServer(api)
	defer srv.Close()

	dial := func(query string) (*websocket.Conn, *http.Response, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/api/v1/machines/m1/preview/connect?"+query, nil)
	}
	nextCall := func() map[string]any {
		t.Helper()
		select {
		case m := <-calls:
			return m
		case <-time.After(10 * time.Second):
			t.Fatal("node preview.open was not called")
			return nil
		}
	}

	raw := "https://93.184.216.34/a?token=secret#frag"
	c, resp, err := dial("url=" + url.QueryEscape(raw) + "&w=800&h=600&dpr=2")
	if err != nil {
		t.Fatalf("public literal dial: %v (status %v)", err, resp)
	}
	call := nextCall()
	c.CloseNow()
	if call["url"] != raw || call["allow_private_network"] != false || call["w"] != 800 || call["h"] != 600 || call["port"] != nil {
		t.Fatalf("public node call = %+v", call)
	}
	for _, tc := range []struct {
		query string
		code  int
	}{
		{"url=" + url.QueryEscape("http://127.0.0.1:5173/"), http.StatusForbidden},
		{"url=" + url.QueryEscape("http://169.254.169.254/latest/meta-data/") + "&allow_private_network=1", http.StatusForbidden},
		{"url=" + url.QueryEscape("file:///etc/passwd"), http.StatusBadRequest},
		{"port=5173&url=" + url.QueryEscape("https://93.184.216.34/"), http.StatusBadRequest},
		{"port=0", http.StatusBadRequest},
	} {
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/machines/m1/preview/connect?"+tc.query, nil))
		if rec.Code != tc.code {
			t.Fatalf("%s: status = %d, body %s", tc.query, rec.Code, rec.Body.String())
		}
	}
	select {
	case extra := <-calls:
		t.Fatalf("blocked request reached the node: %+v", extra)
	default:
	}

	c2, resp2, err := dial("url=" + url.QueryEscape("http://127.0.0.1:5173/path?q=1#h") + "&allow_private_network=1")
	if err != nil {
		t.Fatalf("allowed private dial: %v (status %v)", err, resp2)
	}
	call2 := nextCall()
	c2.CloseNow()
	if call2["url"] != "http://127.0.0.1:5173/path?q=1#h" || call2["allow_private_network"] != true {
		t.Fatalf("allowed private node call = %+v", call2)
	}
}

type staticResolver struct {
	ips []net.IPAddr
}

func (r staticResolver) LookupIPAddr(context.Context, string) ([]net.IPAddr, error) {
	return r.ips, nil
}

func urlWSQuery(raw string) string {
	return "url=" + url.QueryEscape(raw)
}

func readWSErrorFrame(t *testing.T, wsURL string) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, resp, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial %s: %v (status %v)", wsURL, err, resp)
	}
	defer c.CloseNow()
	_, msg, err := c.Read(ctx)
	if err != nil {
		t.Fatalf("read error frame: %v", err)
	}
	var frame map[string]any
	if err := json.Unmarshal(msg, &frame); err != nil {
		t.Fatalf("decode frame %q: %v", msg, err)
	}
	if frame["t"] != "error" {
		t.Fatalf("frame = %v, want t=error", frame)
	}
	return frame
}

// URL previews require the same own registered full-device credential as /open-url, not just Full: an un-exchanged
// pairing token or another device's credential is refused with HTTP 403 before any upgrade or node call, while the
// legacy port preview keeps its Full-only rule.
func TestPreviewURLRequiresOwnUserDeviceAndKeepsPortMode(t *testing.T) {
	info := previeworigin.NodeInfo{Protocol: 1, Version: "test", Capabilities: []string{nodeproto.Preview, nodeproto.PreviewURL}}
	calls := make(chan map[string]any, 4)
	machine := previeworigin.Machine{
		ConfigName:  "box",
		Name:        func() string { return "Box" },
		Info:        func() previeworigin.NodeInfo { return info },
		PortAllowed: func(int) bool { return true },
		PortStreams: func() *streams.Mux { return streams.New(func(string, any) error { return nil }) },
		Call: func(_ context.Context, method string, params any, _ any) error {
			if m, ok := params.(map[string]any); ok {
				calls <- m
			}
			return nil
		},
	}
	var allowUserDevice atomic.Bool
	var streamSeq atomic.Int32
	deps := previeworigin.Deps{
		WithMachine: func(next func(http.ResponseWriter, *http.Request, previeworigin.Machine)) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) { next(w, r, machine) }
		},
		Grant:           func(http.ResponseWriter, *http.Request) {},
		Full:            func(*http.Request) bool { return true },
		UserDeviceWrite: func(*http.Request) bool { return allowUserDevice.Load() },
		TrackRelayed:    func(r *http.Request) (*http.Request, func()) { return r, func() {} },
		CallErr: func(w http.ResponseWriter, _ *http.Request, err error) {
			http.Error(w, err.Error(), http.StatusBadGateway)
		},
		StreamID:   func() string { return "v" + strconv.Itoa(int(streamSeq.Add(1))) },
		MaxStreams: 8,
	}
	api := http.NewServeMux()
	previeworigin.RegisterRoutes(api, deps)
	srv := httptest.NewServer(api)
	defer srv.Close()
	ws := func(query string) string {
		return "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/v1/machines/m1/preview/connect?" + query
	}

	// Full alone (an un-exchanged pairing credential or a non-own device) cannot open a URL preview.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if c, resp, err := websocket.Dial(ctx, ws(urlWSQuery("https://93.184.216.34/")), nil); err == nil {
		c.CloseNow()
		t.Fatal("non-user-device credential upgraded a URL preview")
	} else if resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-user-device refusal status = %v (%v)", resp, err)
	}
	select {
	case got := <-calls:
		t.Fatalf("refused URL preview called the node: %+v", got)
	default:
	}

	// A nil predicate fails closed.
	nilDeps := deps
	nilDeps.UserDeviceWrite = nil
	nilMux := http.NewServeMux()
	previeworigin.RegisterRoutes(nilMux, nilDeps)
	rec := httptest.NewRecorder()
	nilMux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/machines/m1/preview/connect?"+urlWSQuery("https://93.184.216.34/"), nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("nil UserDeviceWrite: %d %s", rec.Code, rec.Body.String())
	}

	// The owner's own signed-in full device is allowed.
	allowUserDevice.Store(true)
	c, resp, err := websocket.Dial(ctx, ws(urlWSQuery("https://93.184.216.34/")), nil)
	if err != nil {
		t.Fatalf("own user device URL preview: %v (status %v)", err, resp)
	}
	select {
	case got := <-calls:
		if got["url"] != "https://93.184.216.34/" || got["port"] != nil {
			t.Fatalf("own user device node call = %+v", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("own user device URL preview did not call the node")
	}
	c.CloseNow()

	// Legacy port preview still gates on Full only, even when UserDeviceWrite is false.
	allowUserDevice.Store(false)
	c2, resp2, err := websocket.Dial(ctx, ws("port=5173&path=/app"), nil)
	if err != nil {
		t.Fatalf("legacy port preview: %v (status %v)", err, resp2)
	}
	select {
	case got := <-calls:
		if got["port"] != 5173 || got["url"] != nil {
			t.Fatalf("legacy port node call = %+v", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("legacy port preview did not call the node")
	}
	c2.CloseNow()
}

// Policy refusals and outdated nodes answer a WebSocket upgrade with a structured error frame instead of an
// unreadable HTTP refusal, never calling the node; the audit row keeps the host and accurate reason.
func TestPreviewURLPolicyRefusalFramesAndHostAudit(t *testing.T) {
	caps := []string{nodeproto.Preview, nodeproto.PreviewURL}
	var nodeCalls atomic.Int32
	type lockedAudits struct {
		mu   sync.Mutex
		rows []urlAudit
	}
	addAudit := func(l *lockedAudits, mid, action string, raw []byte) {
		var detail map[string]any
		_ = json.Unmarshal(raw, &detail)
		l.mu.Lock()
		l.rows = append(l.rows, urlAudit{mid, action, detail})
		l.mu.Unlock()
	}
	lastAudit := func(l *lockedAudits) urlAudit {
		t.Helper()
		l.mu.Lock()
		defer l.mu.Unlock()
		if len(l.rows) == 0 {
			t.Fatal("no audit row")
		}
		return l.rows[len(l.rows)-1]
	}
	newServer := func(capabilities []string, resolver netaddr.Resolver) (*httptest.Server, *lockedAudits) {
		audits := &lockedAudits{}
		info := previeworigin.NodeInfo{Protocol: 1, Version: "test", Capabilities: capabilities}
		streamMux := streams.New(func(string, any) error { return nil })
		machine := previeworigin.Machine{
			ConfigName:  "box",
			Name:        func() string { return "Box" },
			Info:        func() previeworigin.NodeInfo { return info },
			PortStreams: func() *streams.Mux { return streamMux },
			Call: func(context.Context, string, any, any) error {
				nodeCalls.Add(1)
				return nil
			},
		}
		deps := previeworigin.Deps{
			WithMachine: func(next func(http.ResponseWriter, *http.Request, previeworigin.Machine)) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) { next(w, r, machine) }
			},
			Grant:           func(http.ResponseWriter, *http.Request) {},
			Full:            func(*http.Request) bool { return true },
			UserDeviceWrite: func(*http.Request) bool { return true },
			TrackRelayed:    func(r *http.Request) (*http.Request, func()) { return r, func() {} },
			CallErr: func(w http.ResponseWriter, _ *http.Request, err error) {
				http.Error(w, err.Error(), http.StatusBadGateway)
			},
			StreamID:   func() string { return "v1" },
			MaxStreams: 8,
			Resolver:   resolver,
			Audit:      func(_ *http.Request, mid, action string, raw []byte) { addAudit(audits, mid, action, raw) },
		}
		api := http.NewServeMux()
		previeworigin.RegisterRoutes(api, deps)
		srv := httptest.NewServer(api)
		t.Cleanup(srv.Close)
		return srv, audits
	}
	ws := func(srv *httptest.Server, raw string) string {
		return "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/v1/machines/m1/preview/connect?" + urlWSQuery(raw)
	}
	privateResolver := staticResolver{ips: []net.IPAddr{{IP: net.ParseIP("10.0.0.5")}}}

	srv, audits := newServer(caps, privateResolver)
	frame := readWSErrorFrame(t, ws(srv, "http://public.example.test/secret?token=abc#frag"))
	if frame["code"] != "link_private_network_blocked" {
		t.Fatalf("public DNS private frame = %v", frame)
	}
	if nodeCalls.Load() != 0 {
		t.Fatalf("refused URL called the node %d times", nodeCalls.Load())
	}
	row := lastAudit(audits)
	if row.action != "preview_url_blocked" || row.detail["outcome"] != "private_blocked" || row.detail["reason"] != "private_blocked" ||
		row.detail["host"] != "public.example.test" || row.detail["scheme"] != "http" || row.detail["private_network"] != false {
		t.Fatalf("private audit row = %+v", row)
	}
	for _, v := range row.detail {
		if str, ok := v.(string); ok && (strings.Contains(str, "secret") || strings.Contains(str, "token") || strings.Contains(str, "frag") || strings.Contains(str, "/secret")) {
			t.Fatalf("private audit leaked %q: %+v", str, row.detail)
		}
	}

	frame = readWSErrorFrame(t, ws(srv, "http://169.254.169.254/latest/meta-data/"))
	if frame["code"] != "link_metadata_blocked" {
		t.Fatalf("metadata frame = %v", frame)
	}
	row = lastAudit(audits)
	if row.detail["outcome"] != "metadata_blocked" || row.detail["reason"] != "metadata_blocked" || row.detail["host"] != "169.254.169.254" {
		t.Fatalf("metadata audit row = %+v", row)
	}

	frame = readWSErrorFrame(t, ws(srv, "file:///etc/passwd"))
	if frame["code"] != "link_url_invalid" {
		t.Fatalf("invalid frame = %v", frame)
	}
	row = lastAudit(audits)
	if row.detail["outcome"] != "invalid_url" || row.detail["reason"] != "invalid_url" {
		t.Fatalf("invalid audit row = %+v", row)
	}
	if _, ok := row.detail["host"]; ok {
		t.Fatalf("invalid scheme should have no host detail: %+v", row.detail)
	}

	// An outdated node with a valid public URL answers node_outdated as an error frame without calling the node.
	nodeCalls.Store(0)
	oldSrv, oldAudits := newServer([]string{nodeproto.Preview}, nil)
	frame = readWSErrorFrame(t, ws(oldSrv, "https://93.184.216.34/"))
	if frame["code"] != "node_outdated" {
		t.Fatalf("old node frame = %v", frame)
	}
	row = lastAudit(oldAudits)
	if row.detail["outcome"] != "node_outdated" || row.detail["host"] != "93.184.216.34" || row.detail["scheme"] != "https" {
		t.Fatalf("old node audit row = %+v", row.detail)
	}
	if nodeCalls.Load() != 0 {
		t.Fatalf("outdated node was called %d times", nodeCalls.Load())
	}

	// Plain non-WebSocket HTTP requests keep the JSON status response.
	plain := httptest.NewRecorder()
	srv.Config.Handler.ServeHTTP(plain, httptest.NewRequest("GET", "/api/v1/machines/m1/preview/connect?"+urlWSQuery("http://10.0.0.5/"), nil))
	if plain.Code != http.StatusForbidden || !strings.Contains(plain.Body.String(), "link_private_network_blocked") {
		t.Fatalf("plain HTTP refusal: %d %s", plain.Code, plain.Body.String())
	}
}

// TestPreviewConnectURLPropagatesEphemeralProfile checks that preview.open's additive ephemeral_profile flag reaches
// clients on the ready frame, and that a durable profile leaves the frame unchanged.
func TestPreviewConnectURLPropagatesEphemeralProfile(t *testing.T) {
	for _, tc := range []struct {
		name      string
		ephemeral bool
	}{
		{"ephemeral", true},
		{"durable", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := previeworigin.NodeInfo{Protocol: 1, Version: "test", Capabilities: []string{nodeproto.Preview, nodeproto.PreviewURL}}
			var hubMux, nodeMux *streams.Mux
			hubMux = streams.New(func(event string, params any) error {
				raw, _ := json.Marshal(params)
				nodeMux.Event(event, raw)
				return nil
			})
			nodeMux = streams.New(func(event string, params any) error {
				raw, _ := json.Marshal(params)
				hubMux.Event(event, raw)
				return nil
			})
			var streamID atomic.Int32
			machine := previeworigin.Machine{
				ConfigName:  "box",
				Name:        func() string { return "Box" },
				Info:        func() previeworigin.NodeInfo { return info },
				PortStreams: func() *streams.Mux { return hubMux },
				Call: func(_ context.Context, method string, params any, out any) error {
					if method != "preview.open" {
						return nil
					}
					id, _ := params.(map[string]any)["id"].(string)
					raw, _ := json.Marshal(map[string]any{"browser": "Chrome 131", "mode": "url", "ephemeral_profile": tc.ephemeral})
					if err := json.Unmarshal(raw, out); err != nil {
						return err
					}
					go func() {
						if nodeMux.Open(id) != nil {
							return
						}
						c, s := net.Pipe()
						nodeMux.Start(id, c)
						_ = preview.WriteFrame(s, preview.Text, []byte(`{"t":"ready","browser":"Chrome 131","w":800,"h":600}`))
					}()
					return nil
				},
			}
			deps := previeworigin.Deps{
				WithMachine: func(next func(http.ResponseWriter, *http.Request, previeworigin.Machine)) http.HandlerFunc {
					return func(w http.ResponseWriter, r *http.Request) { next(w, r, machine) }
				},
				Grant:           func(http.ResponseWriter, *http.Request) {},
				Full:            func(*http.Request) bool { return true },
				UserDeviceWrite: func(*http.Request) bool { return true },
				TrackRelayed:    func(r *http.Request) (*http.Request, func()) { return r, func() {} },
				CallErr: func(w http.ResponseWriter, _ *http.Request, err error) {
					http.Error(w, err.Error(), http.StatusBadGateway)
				},
				StreamID:   func() string { return "v" + strconv.Itoa(int(streamID.Add(1))) },
				MaxStreams: 8,
			}
			api := http.NewServeMux()
			previeworigin.RegisterRoutes(api, deps)
			srv := httptest.NewServer(api)
			defer srv.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/api/v1/machines/m1/preview/connect?url="+url.QueryEscape("https://93.184.216.34/"), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer c.CloseNow()
			_, data, err := c.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			if got["t"] != "ready" || got["browser"] != "Chrome 131" {
				t.Fatalf("ready frame = %v", got)
			}
			v, ok := got["ephemeral_profile"]
			if tc.ephemeral && v != true {
				t.Fatalf("ephemeral ready frame = %v, want ephemeral_profile true", got)
			}
			if !tc.ephemeral && ok {
				t.Fatalf("durable ready frame = %v, want ephemeral_profile omitted", got)
			}
		})
	}
}
