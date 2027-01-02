package runtimehost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestDaemonConfigIsChecked(t *testing.T) {
	good := map[string]any{"id": "acme", "url": "ws://127.0.0.1:1/x", "token": "t"}
	with := func(k string, v any) map[string]any {
		m := map[string]any{}
		for a, b := range good {
			m[a] = b
		}
		if v == nil {
			delete(m, k)
		} else {
			m[k] = v
		}
		return m
	}
	cases := []struct {
		entry map[string]any
		ok    bool
	}{
		{good, true},
		{with("id", "Acme"), false},
		{with("id", "a.b"), false}, // the first dot of a session id ends the daemon's id
		{with("id", strings.Repeat("a", 33)), false},
		{with("url", "http://127.0.0.1:1/x"), true},
		{with("url", "ftp://127.0.0.1/x"), false},
		{with("url", "ws://user:pw@127.0.0.1/x"), false},
		{with("token", nil), false},
		{with("token_file", "/tmp/x"), false}, // both
		{with("launcher", "has space"), false},
		{with("agent", "bad agent"), false},
	}
	for _, c := range cases {
		b, _ := json.Marshal(map[string]any{"daemons": []any{c.entry}})
		got, errs := parseDaemons(b)
		if (len(got) == 1) != c.ok || (len(errs) == 0) != c.ok {
			t.Errorf("%v: got %v, errors %v", c.entry, got, errs)
		}
		for _, e := range errs {
			if strings.Contains(e.Error(), `"t"`) {
				t.Errorf("an error shows the token: %v", e)
			}
		}
	}
	b, _ := json.Marshal(map[string]any{"daemons": []any{good, good, with("id", "other"), map[string]any{"id": "off", "url": "ws://h/x", "token": "t", "disabled": true}}})
	got, errs := parseDaemons(b)
	if _, ok := got["acme"]; ok || got["other"].ID != "other" || len(got) != 1 || len(errs) != 1 {
		t.Fatalf("a twice-listed id connects neither, a disabled one is left out: %v %v", got, errs)
	}
	// Whichever of the two is disabled, and in either order, neither connects.
	off := with("disabled", true)
	for _, pair := range [][2]map[string]any{{off, good}, {good, off}, {off, off}} {
		b, _ := json.Marshal(map[string]any{"daemons": []any{pair[0], pair[1]}})
		got, errs := parseDaemons(b)
		if len(got) != 0 || len(errs) != 1 {
			t.Errorf("%v then %v: got %v, errors %v", pair[0]["disabled"], pair[1]["disabled"], got, errs)
		}
	}
}

// wsStream turns messages into lines and lines into messages, whatever the sizes.
func TestDaemonStreamFramesLines(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		ctx := context.Background()
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"a":1}`))
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"b":"`+strings.Repeat("x", 100000)+`"}`))
		_, got, err := c.Read(ctx)
		if err == nil {
			_ = c.Write(ctx, websocket.MessageText, got) // echo what the stream wrote
		}
		_, _, _ = c.Read(ctx)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	c.SetReadLimit(daemonMaxMessage)
	s := &wsStream{c: c, ctx: ctx}
	if _, err := s.Write([]byte("{\"c\":3}\n")); err != nil {
		t.Fatal(err)
	}
	var lines []string
	buf := make([]byte, 7) // smaller than any message
	var cur []byte
	for len(lines) < 3 {
		n, err := s.Read(buf)
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range buf[:n] {
			if b == '\n' {
				lines = append(lines, string(cur))
				cur = nil
			} else {
				cur = append(cur, b)
			}
		}
	}
	if lines[0] != `{"a":1}` || len(lines[1]) != 100008 || lines[2] != `{"c":3}` {
		t.Fatalf("lines %q / %d / %q", lines[0], len(lines[1]), lines[2])
	}
	_ = s.Close()
	_, err = s.Read(buf)
	if err == nil || errors.Is(err, io.ErrShortBuffer) {
		t.Fatalf("read after close: %v", err)
	}
}

// A message is one JSON object whatever its whitespace (docs/integrations/daemons.md "Frames"): a daemon that pretty-prints its JSON
// is still heard, and a message that ends without a newline is still its own line.
func TestDaemonMessagesMaySpanLines(t *testing.T) {
	got := make(chan json.RawMessage, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := r.Context()
		_ = c.Write(ctx, websocket.MessageText, []byte("{\n  \"id\": \"d1\",\n  \"method\": \"ping\",\r\n  \"params\": {\"a\": [1,\n 2]}\n}"))
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"id":"d2","method":"ping","params":{"b":true}}`))
		for range 2 {
			_, b, err := c.Read(ctx)
			if err != nil {
				return
			}
			got <- b
		}
		<-ctx.Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	stream := &wsStream{c: ws, ctx: ctx}
	p := rpc.New("n", stream)
	p.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		return map[string]any{"method": method, "params": params}, nil
	}
	go func() { _ = p.Serve(ctx, stream) }()
	want := map[string]string{"d1": `{"a":[1,2]}`, "d2": `{"b":true}`}
	for range 2 {
		select {
		case b := <-got:
			var m struct {
				ID     string `json:"id"`
				Result struct {
					Params json.RawMessage `json:"params"`
				} `json:"result"`
			}
			if err := json.Unmarshal(b, &m); err != nil {
				t.Fatalf("%s: %v", b, err)
			}
			var c bytes.Buffer
			_ = json.Compact(&c, m.Result.Params)
			if w, ok := want[m.ID]; !ok || c.String() != w {
				t.Fatalf("answer %s", b)
			}
			delete(want, m.ID)
		case <-time.After(5 * time.Second):
			t.Fatalf("no answer to %v: a message with newlines in it was dropped", want)
		}
	}
}
func TestDaemonUsageReportNamespace(t *testing.T) {
	var out bytes.Buffer
	l := daemonLink{cfg: daemonConfig{ID: "remote"}, rp: rpc.New("test", &out)}
	l.fromDaemonEvent("usage.report", json.RawMessage(`{"session_id":"s1","request_id":"r1","output":3}`))
	var event struct {
		Event  string
		Params struct {
			SessionID string `json:"session_id"`
			RequestID string `json:"request_id"`
			Output    int
		}
	}
	if err := json.Unmarshal(out.Bytes(), &event); err != nil {
		t.Fatal(err)
	}
	if event.Event != "usage.report" || event.Params.SessionID != "remote.s1" || event.Params.RequestID != "r1" || event.Params.Output != 3 {
		t.Fatalf("event %+v", event)
	}
	out.Reset()
	l.fromDaemonEvent("usage.report", json.RawMessage(`{"session_id":"invalid id"}`))
	if out.Len() != 0 {
		t.Fatal("invalid id forwarded")
	}
}
func TestDaemonLinkForwardsSessionLive(t *testing.T) {
	var out bytes.Buffer
	l := &daemonLink{cfg: daemonConfig{ID: "remote"}, rp: rpc.New("d", &out)}
	l.fromDaemonEvent("session.live", json.RawMessage(`{"session_id":"s1","live":{"verb":"Thinking","tokens_down":55,"at":"2026-12-02T07:00:01.500Z"}}`))
	var evs []struct {
		SessionID string             `json:"session_id"`
		Live      *proto.SessionLive `json:"live"`
	}
	dec := json.NewDecoder(&out)
	for dec.More() {
		var ev struct {
			Event  string
			Params json.RawMessage
		}
		if err := dec.Decode(&ev); err != nil {
			t.Fatal(err)
		}
		if ev.Event == "session.live" {
			evs = append(evs, struct {
				SessionID string             `json:"session_id"`
				Live      *proto.SessionLive `json:"live"`
			}{})
			if err := json.Unmarshal(ev.Params, &evs[len(evs)-1]); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(evs) != 1 || evs[0].SessionID != "remote.s1" || evs[0].Live == nil || evs[0].Live.TokensDown != 55 {
		t.Fatalf("unexpected daemon live relay: %+v", evs)
	}
}
func TestDaemonRejectsForeignArchiveIDs(t *testing.T) {
	ctx := t.Context()
	for _, m := range []string{"session.archive", "session.unarchive"} {
		for _, id := range []string{"s1", "other.s1", "0a1b2c3d-unknown", "acme.", "acme.../bad"} {
			if _, err := (&daemonLink{cfg: daemonConfig{ID: "acme"}}).toDaemon(ctx, m, rawJSON(map[string]any{"session_id": id})); runtimeextras.RPCCode(err) != "not_found" {
				t.Fatalf("daemonLink(%s, %q): %v", m, id, err)
			}
		}
	}
}

func TestDaemonRejectsForeignSubagentIDs(t *testing.T) {
	link := &daemonLink{cfg: daemonConfig{ID: "acme"}}
	for _, id := range []string{"other.s1@c1", "acme.s1@", "acme.@c1"} {
		if in, ok := link.inner(id); ok {
			t.Fatalf("%q is the daemon's %q", id, in)
		}
	}
}
