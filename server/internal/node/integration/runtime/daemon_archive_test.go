package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/runtimehost"
	"github.com/nwverse/persona/server/internal/rpc"
)

type wsLineStream struct {
	c   *websocket.Conn
	ctx context.Context
	r   io.Reader
	nl  bool
}

func (s *wsLineStream) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if s.nl {
			s.nl = false
			p[0] = '\n'
			return 1, nil
		}
		if s.r == nil {
			_, r, err := s.c.Reader(s.ctx)
			if err != nil {
				return 0, err
			}
			s.r = r
		}
		n, err := s.r.Read(p)
		for i, b := range p[:n] {
			if b == '\n' {
				p[i] = ' '
			}
		}
		if errors.Is(err, io.EOF) {
			s.r, s.nl = nil, true
			if n > 0 {
				return n, nil
			}
			continue
		}
		return n, err
	}
}

func (s *wsLineStream) Write(p []byte) (int, error) {
	msg := bytes.TrimRight(p, "\n")
	ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
	defer cancel()
	if err := s.c.Write(ctx, websocket.MessageText, msg); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (s *wsLineStream) Close() error { return s.c.Close(websocket.StatusNormalClosure, "") }

type fakeArchiveDaemon struct {
	srv   *httptest.Server
	token string
	hello map[string]any

	mu       sync.Mutex
	peer     *rpc.Peer
	helloRes map[string]any
	calls    map[string][]json.RawMessage
}

func startFakeArchiveDaemon(t *testing.T, token string, hello map[string]any) *fakeArchiveDaemon {
	t.Helper()
	d := &fakeArchiveDaemon{
		token: token,
		hello: hello,
		calls: map[string][]json.RawMessage{},
	}
	d.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+d.token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{runtimehost.DaemonSubprotocol}})
		if err != nil {
			return
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stream := &wsLineStream{c: c, ctx: ctx}
		p := rpc.New("d", stream)
		p.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
			d.mu.Lock()
			d.calls[method] = append(d.calls[method], append(json.RawMessage(nil), params...))
			d.mu.Unlock()
			return map[string]any{"ok": true}, nil
		}
		d.mu.Lock()
		d.peer = p
		d.mu.Unlock()
		go func() {
			hctx, hcancel := context.WithTimeout(ctx, 5*time.Second)
			defer hcancel()
			var res map[string]any
			if err := p.Call(hctx, "runtime.hello", d.hello, &res); err == nil {
				d.mu.Lock()
				d.helloRes = res
				d.mu.Unlock()
			}
		}()
		_ = p.Serve(ctx, stream)
		c.CloseNow()
	}))
	t.Cleanup(d.srv.Close)
	return d
}

func (d *fakeArchiveDaemon) url() string {
	return "ws" + strings.TrimPrefix(d.srv.URL, "http") + "/persona"
}

func (d *fakeArchiveDaemon) pushSessions(t *testing.T, sessions []map[string]any) {
	t.Helper()
	waitFor(t, "daemon hello", func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.helloRes != nil && d.peer != nil
	})
	d.mu.Lock()
	p := d.peer
	d.mu.Unlock()
	if err := p.Notify("runtime.sessions", map[string]any{"sessions": sessions}); err != nil {
		t.Fatalf("notify runtime.sessions: %v", err)
	}
}

func (d *fakeArchiveDaemon) got(method string) []json.RawMessage {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]json.RawMessage(nil), d.calls[method]...)
}

// TestDaemonArchiveCapabilityParity verifies end-to-end through a real RuntimeHost and Node:
//  1. A persona-runtime.v1 daemon declaring caps.archive receives session.archive and
//     session.unarchive with its `<daemon_id>.` prefix stripped;
//  2. A legacy daemon omitting caps.archive keeps unsupported behavior and receives no call;
//  3. Calls targeting sessions without the daemon's prefix (local or another daemon's) are
//     never forwarded to that daemon.
func TestDaemonArchiveCapabilityParity(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PERSONA_HOME", "")
	t.Setenv("HERDR_SOCKET_PATH", filepath.Join(home, "herdr.sock"))

	dataDir := filepath.Join(home, ".persona")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatalf("mkdir dataDir: %v", err)
	}

	dWith := startFakeArchiveDaemon(t, "tok-with", map[string]any{
		"runtime": "withcap",
		"name":    "WithCap",
		"caps":    map[string]any{"start": true, "send": true, "interrupt": true, "archive": true},
	})
	dWithout := startFakeArchiveDaemon(t, "tok-without", map[string]any{
		"runtime": "legacy",
		"name":    "Legacy",
		"caps":    map[string]any{"start": true, "send": true, "interrupt": true},
	})

	daemonsJSON, _ := json.Marshal(map[string]any{
		"daemons": []map[string]any{
			{"id": "acme", "name": "Acme", "url": dWith.url(), "token": "tok-with"},
			{"id": "legacy", "name": "Legacy", "url": dWithout.url(), "token": "tok-without"},
		},
	})
	if err := os.WriteFile(filepath.Join(dataDir, "daemons.json"), daemonsJSON, 0o600); err != nil {
		t.Fatalf("write daemons.json: %v", err)
	}

	cfg := node.LocalConfig{
		DataDir:     dataDir,
		AttachPath:  filepath.Join(home, "attach.sock"),
		HookPath:    filepath.Join(home, "hook.sock"),
		RuntimePath: filepath.Join(home, "runtime.sock"),
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	transport, err := node.OpenResidentTransport(ctx, cfg)
	if err != nil {
		t.Fatalf("open resident transport: %v", err)
	}
	defer transport.Close()

	rh := runtimehost.New("test", cfg.RuntimePath, node.RuntimeConfig(cfg.DataDir))
	hubConn, nodeConn := net.Pipe()
	extra := make(chan net.Conn, 1)
	extra <- nodeConn
	doneAttach := make(chan struct{})
	go func() {
		defer close(doneAttach)
		_ = node.AttachWithTransport(ctx, func() (*node.Node, error) {
			return node.New("test")
		}, extra, rh, transport)
	}()

	hub := rpc.New("hub", hubConn)
	hub.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
		return map[string]any{}, nil
	}
	doneHub := make(chan struct{})
	go func() {
		defer close(doneHub)
		_ = hub.Serve(ctx, hubConn)
	}()
	defer func() {
		cancel()
		_ = hubConn.Close()
		_ = nodeConn.Close()
		transport.Close()
		select {
		case <-doneAttach:
		case <-time.After(5 * time.Second):
		}
		select {
		case <-doneHub:
		case <-time.After(5 * time.Second):
		}
	}()

	dWith.pushSessions(t, []map[string]any{{"session_id": "s1", "cwd": "/w", "status": "idle"}})
	dWithout.pushSessions(t, []map[string]any{{"session_id": "s2", "cwd": "/w", "status": "idle"}})

	waitFor(t, "both daemon sessions listed", func() bool {
		cctx, ccancel := context.WithTimeout(ctx, 2*time.Second)
		defer ccancel()
		var out struct {
			Sessions []struct {
				SessionID string `json:"session_id"`
			} `json:"sessions"`
		}
		if err := hub.Call(cctx, "sessions.list", map[string]any{}, &out); err != nil {
			return false
		}
		var seenAcme, seenLegacy bool
		for _, s := range out.Sessions {
			if s.SessionID == "acme.s1" {
				seenAcme = true
			}
			if s.SessionID == "legacy.s2" {
				seenLegacy = true
			}
		}
		return seenAcme && seenLegacy
	})

	type archiveResp struct {
		Native string `json:"native"`
		Via    string `json:"via"`
	}

	// 1. Daemon declaring caps.archive receives session.archive and session.unarchive with stripped session_id.
	for _, method := range []string{"session.archive", "session.unarchive"} {
		cctx, ccancel := context.WithTimeout(ctx, 5*time.Second)
		var res archiveResp
		err := hub.Call(cctx, method, map[string]any{"session_id": "acme.s1"}, &res)
		ccancel()
		if err != nil || res.Native != "done" || res.Via != "runtime" {
			t.Fatalf("%s acme.s1: res=%+v err=%v", method, res, err)
		}
		got := dWith.got(method)
		if len(got) != 1 {
			t.Fatalf("%s calls on dWith = %d, want 1", method, len(got))
		}
		var p map[string]any
		if err := json.Unmarshal(got[0], &p); err != nil || p["session_id"] != "s1" {
			t.Fatalf("%s forwarded payload = %s (err %v), want session_id=s1", method, got[0], err)
		}
	}

	// 2. Daemon without caps.archive returns unsupported and never receives archive RPCs.
	for _, method := range []string{"session.archive", "session.unarchive"} {
		cctx, ccancel := context.WithTimeout(ctx, 5*time.Second)
		var res archiveResp
		err := hub.Call(cctx, method, map[string]any{"session_id": "legacy.s2"}, &res)
		ccancel()
		if err != nil || res.Native != "unsupported" {
			t.Fatalf("%s legacy.s2: res=%+v err=%v", method, res, err)
		}
		if len(dWithout.got(method)) != 0 {
			t.Fatalf("legacy daemon received %s without caps.archive", method)
		}
	}

	// 3. Unprefixed / foreign session IDs never reach acme daemon.
	for _, method := range []string{"session.archive", "session.unarchive"} {
		cctx, ccancel := context.WithTimeout(ctx, 5*time.Second)
		var res archiveResp
		_ = hub.Call(cctx, method, map[string]any{"session_id": "0a1b2c3d-local"}, &res)
		ccancel()
	}
	if len(dWith.got("session.archive")) != 1 || len(dWith.got("session.unarchive")) != 1 {
		t.Fatalf("foreign archive calls leaked to acme daemon: archive=%d unarchive=%d",
			len(dWith.got("session.archive")), len(dWith.got("session.unarchive")))
	}
}
