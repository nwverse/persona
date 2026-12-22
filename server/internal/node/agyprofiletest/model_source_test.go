package agyprofiletest_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
)

type capturedAgyChannel struct {
	Channel struct {
		ID    string            `json:"id"`
		Scope string            `json:"scope"`
		Env   map[string]string `json:"env"`
	} `json:"channel"`
}

func TestAgyModelSourceSessionStartSendReuseAndEmptyAndLegacyCaps(t *testing.T) {
	var hdrMu sync.Mutex
	var gotRole, gotTodo, gotSession string
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hdrMu.Lock()
		gotRole = r.Header.Get(modelhttp.RoleHeader)
		gotTodo = r.Header.Get(modelhttp.TodoHeader)
		gotSession = r.Header.Get(modelhttp.SessionHeader)
		hdrMu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer gw.Close()
	t.Setenv(modelhttp.SourceHostsEnv, "127.0.0.1")

	t.Run("channel_scope_supported_start_and_send_reuse_same_scope_and_rebind_session", func(t *testing.T) {
		hub, sock, cleanup := startResidentAgyPeer(t, nil)
		defer cleanup()

		workDir := filepath.Join(t.TempDir(), "work")
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			t.Fatal(err)
		}

		if _, err := hubCallRaw(t, hub, "launchers.managed", map[string]any{
			"launchers": []proto.ManagedLauncher{
				{Name: "managed-agy-gw", Agent: "agy", BaseURL: gw.URL, APIKey: "fixture-key", Rev: "r1"},
			},
		}); err != nil {
			t.Fatalf("launchers.managed: %v", err)
		}

		const realSID = "agy-11111111-1111-1111-1111-111111111111"
		fr := dialFakeAgy(t, sock, map[string]any{"channel_scope": true, "input": true})
		fr.answer = func(method string, _ json.RawMessage) (any, error) {
			if method == "session.start" {
				sess := proto.Session{
					SessionID: realSID,
					Agent:     "agy",
					Launcher:  "managed-agy-gw",
					Cwd:       workDir,
					Status:    proto.StatusIdle,
				}
				_ = fr.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{sess}})
				return map[string]any{"session": sess}, nil
			}
			return map[string]any{"ok": true}, nil
		}

		// Turn 1: session.start without session_id but with task_agent model_source.
		if _, err := hubCallRaw(t, hub, "session.start", map[string]any{
			"cwd":          workDir,
			"launcher":     "managed-agy-gw",
			"host":         proto.HostAgy,
			"prompt":       "turn 1",
			"model_source": modelhttp.Source{Role: "task_agent", Todo: "todo_agy_scope"},
		}); err != nil {
			t.Fatalf("session.start: %v", err)
		}

		starts := fr.got("session.start")
		if len(starts) != 1 {
			t.Fatalf("expected 1 runtime session.start, got %d", len(starts))
		}
		var startCap capturedAgyChannel
		if err := json.Unmarshal(starts[0], &startCap); err != nil {
			t.Fatalf("unmarshal start channel: %v", err)
		}
		startURL := startCap.Channel.Env["GOOGLE_GEMINI_BASE_URL"]
		if startCap.Channel.Scope == "" || !strings.HasPrefix(startURL, "http://127.0.0.1:") || !strings.Contains(startURL, "/p/") {
			t.Fatalf("session.start channel not proxied: scope=%q url=%q", startCap.Channel.Scope, startURL)
		}

		// Turn 2: session.send with the companion-assigned session ID must reuse the exact same scope and proxy URL.
		if _, err := hubCallRaw(t, hub, "session.send", map[string]any{
			"session_id":   realSID,
			"text":         "turn 2",
			"model_source": modelhttp.Source{Role: "task_agent", Todo: "todo_agy_scope", Session: realSID},
		}); err != nil {
			t.Fatalf("session.send: %v", err)
		}

		sends := fr.got("session.send")
		if len(sends) != 1 {
			t.Fatalf("expected 1 runtime session.send, got %d", len(sends))
		}
		var sendCap capturedAgyChannel
		if err := json.Unmarshal(sends[0], &sendCap); err != nil {
			t.Fatalf("unmarshal send channel: %v", err)
		}
		sendURL := sendCap.Channel.Env["GOOGLE_GEMINI_BASE_URL"]
		if sendCap.Channel.Scope != startCap.Channel.Scope || sendURL != startURL {
			t.Fatalf("session.send drifted scope/url: start=(%q, %q) vs send=(%q, %q)",
				startCap.Channel.Scope, startURL, sendCap.Channel.Scope, sendURL)
		}

		// Requests sent through the proxy URL must carry the rebound final session ID as X-Persona-Session.
		resp, err := http.Get(startURL + "/v1beta/models")
		if err != nil {
			t.Fatalf("GET proxy url: %v", err)
		}
		_ = resp.Body.Close()
		hdrMu.Lock()
		rRole, rTodo, rSess := gotRole, gotTodo, gotSession
		hdrMu.Unlock()
		if rRole != "task_agent" || rTodo != "todo_agy_scope" || rSess != realSID {
			t.Fatalf("gateway headers = (%q, %q, %q), want (task_agent, todo_agy_scope, %s)", rRole, rTodo, rSess, realSID)
		}
	})

	t.Run("empty_model_source_does_not_fabricate_background", func(t *testing.T) {
		hub, sock, cleanup := startResidentAgyPeer(t, nil)
		defer cleanup()

		workDir := filepath.Join(t.TempDir(), "work-empty")
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := hubCallRaw(t, hub, "launchers.managed", map[string]any{
			"launchers": []proto.ManagedLauncher{
				{Name: "managed-agy-gw", Agent: "agy", BaseURL: gw.URL, APIKey: "fixture-key", Rev: "r1"},
			},
		}); err != nil {
			t.Fatalf("launchers.managed: %v", err)
		}

		const realSID = "agy-22222222-2222-2222-2222-222222222222"
		fr := dialFakeAgy(t, sock, map[string]any{"channel_scope": true, "input": true})
		fr.answer = func(method string, _ json.RawMessage) (any, error) {
			if method == "session.start" {
				sess := proto.Session{
					SessionID: realSID,
					Agent:     "agy",
					Launcher:  "managed-agy-gw",
					Cwd:       workDir,
					Status:    proto.StatusIdle,
				}
				_ = fr.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{sess}})
				return map[string]any{"session": sess}, nil
			}
			return map[string]any{"ok": true}, nil
		}

		// Start with empty ModelSource must not rewrite channel or persist fake background attribution.
		if _, err := hubCallRaw(t, hub, "session.start", map[string]any{
			"cwd":      workDir,
			"launcher": "managed-agy-gw",
			"host":     proto.HostAgy,
			"prompt":   "plain interactive start",
		}); err != nil {
			t.Fatalf("session.start: %v", err)
		}
		var startCap capturedAgyChannel
		if err := json.Unmarshal(fr.got("session.start")[0], &startCap); err != nil {
			t.Fatal(err)
		}
		if startCap.Channel.Scope != "" || startCap.Channel.Env["GOOGLE_GEMINI_BASE_URL"] != gw.URL {
			t.Fatalf("empty model_source mutated start channel: scope=%q url=%q", startCap.Channel.Scope, startCap.Channel.Env["GOOGLE_GEMINI_BASE_URL"])
		}

		// Follow-up send must also see unproxied original URL (no persisted fake background source).
		if _, err := hubCallRaw(t, hub, "session.send", map[string]any{
			"session_id": realSID,
			"text":       "plain follow-up",
		}); err != nil {
			t.Fatalf("session.send: %v", err)
		}
		var sendCap capturedAgyChannel
		if err := json.Unmarshal(fr.got("session.send")[0], &sendCap); err != nil {
			t.Fatal(err)
		}
		if sendCap.Channel.Scope != "" || sendCap.Channel.Env["GOOGLE_GEMINI_BASE_URL"] != gw.URL {
			t.Fatalf("empty model_source persisted fake attribution on follow-up send: scope=%q url=%q",
				sendCap.Channel.Scope, sendCap.Channel.Env["GOOGLE_GEMINI_BASE_URL"])
		}
	})

	t.Run("legacy_companion_without_channel_scope_gets_zero_intervention", func(t *testing.T) {
		hub, sock, cleanup := startResidentAgyPeer(t, nil)
		defer cleanup()

		workDir := filepath.Join(t.TempDir(), "work-legacy")
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := hubCallRaw(t, hub, "launchers.managed", map[string]any{
			"launchers": []proto.ManagedLauncher{
				{Name: "managed-agy-gw", Agent: "agy", BaseURL: gw.URL, APIKey: "fixture-key", Rev: "r1"},
			},
		}); err != nil {
			t.Fatalf("launchers.managed: %v", err)
		}

		const realSID = "agy-33333333-3333-3333-3333-333333333333"
		// Omit channel_scope from companion hello caps to simulate an older companion during rolling upgrade.
		fr := dialFakeAgy(t, sock, map[string]any{"input": true})
		fr.answer = func(method string, _ json.RawMessage) (any, error) {
			if method == "session.start" {
				return map[string]any{
					"session": proto.Session{
						SessionID: realSID,
						Agent:     "agy",
						Launcher:  "managed-agy-gw",
						Cwd:       workDir,
						Status:    proto.StatusIdle,
					},
				}, nil
			}
			return map[string]any{"ok": true}, nil
		}

		if _, err := hubCallRaw(t, hub, "session.start", map[string]any{
			"cwd":          workDir,
			"launcher":     "managed-agy-gw",
			"host":         proto.HostAgy,
			"prompt":       "legacy companion start",
			"model_source": modelhttp.Source{Role: "task_agent", Todo: "todo_legacy"},
		}); err != nil {
			t.Fatalf("session.start: %v", err)
		}
		var startCap capturedAgyChannel
		if err := json.Unmarshal(fr.got("session.start")[0], &startCap); err != nil {
			t.Fatal(err)
		}
		if startCap.Channel.Scope != "" || startCap.Channel.Env["GOOGLE_GEMINI_BASE_URL"] != gw.URL {
			t.Fatalf("legacy companion without channel_scope was rewritten: scope=%q url=%q",
				startCap.Channel.Scope, startCap.Channel.Env["GOOGLE_GEMINI_BASE_URL"])
		}
	})
}
