//go:build focuslab && windows

package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/node/focusbox"
	"github.com/nwverse/persona/server/internal/rpc"
)

type simulatedQueue struct{ calls atomic.Int32 }

func (*simulatedQueue) Probe(focusbox.Target, focusbox.Message) (string, error) { return "", nil }
func (q *simulatedQueue) Add(_ focusbox.Target, m focusbox.Message) error {
	q.calls.Add(1)
	if m.ID == "lost" {
		return errors.New("lost receipt")
	}
	return nil
}

func TestFocusLoopback(t *testing.T) {
	dir := t.TempDir()
	target := focusbox.Target{Session: "s1", Thread: "one", Home: dir}
	store := focusbox.Store(dir)
	if err := store.Init(target); err != nil {
		t.Fatal(err)
	}
	q := &simulatedQueue{}
	var reached atomic.Int32
	start := func() *httptest.Server {
		ctx, cancel := context.WithCancel(context.Background())
		h2nR, h2nW := io.Pipe()
		n2hR, n2hW := io.Pipe()
		hubSide, nodeSide := rpc.New("h", h2nW), rpc.New("n", n2hW)

		nodeSide.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
			reached.Add(1)
			var cmd focusbox.Command
			var ids struct {
				Session string `json:"session_id"`
			}
			if method != "session.focus" || json.Unmarshal(params, &ids) != nil || ids.Session != "s1" || json.Unmarshal(params, &cmd) != nil {
				return nil, errors.New("bad request")
			}
			return store.Control(target, cmd, func(b focusbox.Box, id, action string) error { _, e := store.Manual(b, id, action, q); return e })
		}
		go func() { _ = hubSide.Serve(ctx, n2hR) }()
		go func() { _ = nodeSide.Serve(ctx, h2nR) }()
		t.Cleanup(func() { cancel(); _ = h2nW.Close(); _ = n2hW.Close() })
		h := &Hub{byID: map[string]*Machine{}, logger: log.New(io.Discard, "", 0)}
		m := newMachine(h, MachineConfig{ID: "m1", Name: "m1"})
		m.peer = hubSide
		h.byID["m1"] = m

		mux := http.NewServeMux()
		h.sessionRoutes(mux)
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Test-Role") == "" {
				http.Error(w, "missing", 401)
				return
			}
			mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{ID: "dev", Role: r.Header.Get("X-Test-Role")})))
		}))
	}
	server := start()
	defer func() { server.Close() }()
	post := func(role, body string, ok bool) focusbox.View {
		t.Helper()
		r, _ := http.NewRequest("POST", server.URL+"/api/v1/sessions/m1/s1/focus", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Test-Role", role)
		resp, e := server.Client().Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		if (resp.StatusCode == 200) != ok || strings.Contains(string(data), "sensitive") {
			t.Fatal(resp.StatusCode, string(data))
		}
		var v focusbox.View
		if ok && (json.Unmarshal(data, &v) != nil || v.Session != "s1" || resp.Header.Get("Cache-Control") != "no-store") {
			t.Fatal(string(data))
		}
		return v
	}
	status := `{"action":"status"}`
	for _, role := range []string{roleAnswer, roleExtension, roleReadOnly, roleScoped, roleLink} {
		post(role, status, false)
	}
	post(roleFull, `{"action":"status","session_id":"s2"}`, false)
	post(roleFull, `{"action":"release-once","id":"m"}`, false)
	if reached.Load() != 0 {
		t.Fatal("unauthorized RPC")
	}
	v := post(roleFull, status, true)
	run := func(action, id string, ok bool) {
		body := map[string]string{"action": action, "revision": v.Revision}
		if id != "" {
			body["id"] = id
		}
		if action == "hold" {
			body["text"] = "sensitive"
		}
		payload, _ := json.Marshal(body)
		next := post(roleFull, string(payload), ok)
		if ok {
			v = next
		}
	}
	run("disable", "", true)
	if v.Enabled {
		t.Fatal("still enabled")
	}
	run("hold", "x", false)
	run("enable", "", true)
	run("hold", "m", true)
	old := fmt.Sprintf(`{"action":"release-once","id":"m","revision":"%s"}`, v.Revision)
	run("hold", "lost", true)
	post(roleFull, old, false)
	run("disable", "", false)
	run("release-once", "lost", false)
	run("cancel", "m", true)
	server.Close()
	server = start()
	v = post(roleFull, status, true)
	if len(v.Rows) != 2 || v.Rows[0].State != "cancelled" || v.Rows[1].State != "held" {
		t.Fatal(v)
	}
	run("release-once", "lost", false)
	server.Close()
	server = start()
	v = post(roleFull, status, true)
	if v.Rows[1].State != "unknown" {
		t.Fatal(v)
	}
	run("release-once", "lost", false)
	run("check", "lost", true)
	run("cancel", "lost", false)
	run("disable", "", false)
	if q.calls.Load() != 1 || v.Rows[1].State != "unknown" {
		t.Fatal("replayed")
	}
}
