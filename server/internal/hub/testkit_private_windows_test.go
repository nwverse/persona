//go:build focuslab && windows

package hub

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/codex/focusbox"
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

func newPrivateLoopback(t *testing.T) (*simulatedQueue, func(), func(string, string, bool) focusbox.View) {
	t.Helper()
	dir := t.TempDir()
	target := focusbox.Target{Session: "s1", Thread: "one", Home: dir}
	store := focusbox.Open(dir)
	if err := store.Init(target); err != nil {
		t.Fatal(err)
	}
	q := &simulatedQueue{}

	start := func() *httptest.Server {
		h := sessionTestHub(t, func(_ context.Context, method string, params json.RawMessage) (any, error) {

			var cmd focusbox.Command
			var ids struct {
				Session string `json:"session_id"`
			}
			if method != "session.focus" || json.Unmarshal(params, &ids) != nil || ids.Session != "s1" || json.Unmarshal(params, &cmd) != nil {
				return nil, errors.New("bad request")
			}
			return store.Control(target, cmd, func(b focusbox.Box, id, action string) error { _, e := store.Manual(b, id, action, q); return e })
		})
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
	t.Cleanup(func() { server.Close() })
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
	return q, func() { server.Close(); server = start() }, post
}
