//go:build !windows

package planstarttest_test

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestRuntimeSupervisionSendsNoTemporaryModel(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	cwd := filepath.Join(h.dir, "assistant")
	const id = "agy-11111111-2222-4333-8444-555555555555"

	type capturedSend struct {
		Model          string `json:"model"`
		Effort         string `json:"effort"`
		TemporaryModel *bool  `json:"temporary_model"`
		Keys           map[string]json.RawMessage
	}
	sends := make(chan capturedSend, 4)
	conn, err := net.DialTimeout("unix", filepath.Join(h.sockDir, "r.sock"), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	peer := rpc.New("mock-rt", conn)
	peer.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case "session.start":
			return map[string]any{"session": proto.Session{SessionID: id, Cwd: cwd, Status: proto.StatusIdle}}, nil
		case "session.send":
			var s capturedSend
			if err := json.Unmarshal(raw, &s); err != nil {
				t.Errorf("unmarshal session.send: %v", err)
			}
			var keys map[string]json.RawMessage
			if err := json.Unmarshal(raw, &keys); err != nil {
				t.Errorf("unmarshal session.send keys: %v", err)
			}
			s.Keys = keys
			sends <- s
		}
		return map[string]bool{"ok": true}, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() { _ = peer.Serve(ctx, conn) }()
	hello := map[string]any{
		"runtime": "mock-rt", "agent": "mock-rt", "name": "Mock RT", "version": "1.0.0", "protocol": 1,
		"launcher":  "mock-rt",
		"launchers": []map[string]any{{"name": "mock-rt", "agent": "mock-rt", "assistant": true}},
		"caps":      map[string]bool{"assistant": true, "send": true, "start": true, "supervision_policy": true},
	}
	if err := peer.Call(ctx, "runtime.hello", hello, nil); err != nil {
		t.Fatal(err)
	}

	// 1. Start and send an ordinary turn with owner effort "low".
	if _, err := h.call("assistant.send", map[string]any{
		"launcher": "mock-rt", "cwd": cwd, "text": "hello", "model": "owner-model", "effort": "low",
	}); err != nil {
		t.Fatalf("owner send: %v", err)
	}
	first := <-sends
	if first.TemporaryModel != nil || first.Model != "owner-model" || first.Effort != "low" {
		t.Fatalf("ordinary turn: %+v", first)
	}

	// 2. Deliver a supervision turn carrying the conversation's own execution (manager convergence, #41500).
	if _, err := h.call("assistant.send", map[string]any{
		"session_id": id, "launcher": "mock-rt", "cwd": cwd, "text": "supervise check",
		"model": "owner-model", "effort": "low",
		"message_source": map[string]any{"kind": proto.SourceSupervision},
	}); err != nil {
		t.Fatalf("supervision send: %v", err)
	}
	sup := <-sends
	if _, present := sup.Keys["temporary_model"]; present {
		t.Fatalf("supervision turn must not emit temporary_model: %+v", sup.Keys)
	}
	if sup.Model != "owner-model" || sup.Effort != "low" {
		t.Fatalf("supervision turn must pass the owner execution through: %+v", sup)
	}

	// 3. Persisted node state keeps the owner's launcher and effort ("low").
	var persisted struct {
		Launcher  string `json:"launcher"`
		AppEffort string `json:"app_effort"`
	}
	if err := json.Unmarshal(h.state(id), &persisted); err != nil {
		t.Fatalf("unmarshal state: %v (%s)", err, string(h.state(id)))
	}
	if persisted.Launcher != "mock-rt" || persisted.AppEffort != "low" {
		t.Fatalf("supervision mutated persisted runtime state: %+v", persisted)
	}
}

func TestNativeClaudeSupervisionWithOwnerExecutionKeepsPersistedState(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	cwd := filepath.Join(h.dir, "assistant")

	// 1. Start a native Claude conversation with follows_setting=true and owner effort="high".
	rawStart, err := h.call("assistant.send", map[string]any{
		"launcher": "claude", "cwd": cwd, "text": "hello owner",
		"model": "claude-opus-4-6", "effort": "high", "follows_setting": true,
	})
	if err != nil {
		t.Fatalf("owner send: %v", err)
	}
	var started struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(rawStart, &started); err != nil || started.SessionID == "" {
		t.Fatalf("unmarshal start session_id: %v (%s)", err, string(rawStart))
	}
	id := started.SessionID

	// Wait for the fake streaming claude turn to settle so the next send can live-switch.
	deadline := time.Now().Add(5 * time.Second)
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for time.Now().Before(deadline) {
		rawList, err := h.call("sessions.list", nil)
		if err == nil {
			var list struct {
				Sessions []proto.Session `json:"sessions"`
			}
			if json.Unmarshal(rawList, &list) == nil {
				idle := false
				for _, s := range list.Sessions {
					if s.SessionID == id && s.Status != proto.StatusWorking {
						idle = true
					}
				}
				if idle {
					break
				}
			}
		}
		<-tick.C
	}

	// 2. Deliver a supervision turn with the conversation's own model, effort and follows setting.
	if _, err := h.call("assistant.send", map[string]any{
		"session_id": id, "launcher": "claude", "cwd": cwd, "text": "supervise check",
		"model": "claude-opus-4-6", "effort": "high", "follows_setting": true,
		"message_source": map[string]any{"kind": proto.SourceSupervision},
	}); err != nil {
		t.Fatalf("supervision send: %v", err)
	}

	// 3. Persisted state keeps the owner model, effort ("high"), AppEffort ("high"), and FollowsSetting (true).
	var persisted struct {
		Launcher       string `json:"launcher"`
		Model          string `json:"model"`
		ModelEffort    string `json:"model_effort"`
		AppEffort      string `json:"app_effort"`
		FollowsSetting bool   `json:"follows_setting"`
	}
	if err := json.Unmarshal(h.state(id), &persisted); err != nil {
		t.Fatalf("unmarshal persisted state: %v (%s)", err, string(h.state(id)))
	}
	if persisted.Model != "claude-opus-4-6" || persisted.ModelEffort != "high" || persisted.AppEffort != "high" || !persisted.FollowsSetting {
		t.Fatalf("supervision turn leaked into persisted state: %+v", persisted)
	}

	// Wait for the supervision turn to finish so the Claude process is idle (p.model.supervision == true).
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rawList, err := h.call("sessions.list", nil)
		if err == nil {
			var list struct {
				Sessions []proto.Session `json:"sessions"`
			}
			if json.Unmarshal(rawList, &list) == nil {
				idle := false
				for _, s := range list.Sessions {
					if s.SessionID == id && s.Status != proto.StatusWorking {
						idle = true
					}
				}
				if idle {
					break
				}
			}
		}
		<-tick.C
	}

	// 4. An explicit user effort edit while the idle process still carries the supervision delivery flag must
	// apply normally. Test both a new effort ("medium") and the current effort ("high").
	for _, wantEffort := range []string{"medium", "high"} {
		if _, err := h.call("session.modes", map[string]any{
			"session_id": id,
			"effort":     wantEffort,
		}); err != nil {
			t.Fatalf("session.modes(effort=%q) on idle supervision Claude proc: %v", wantEffort, err)
		}
		persisted = struct {
			Launcher       string `json:"launcher"`
			Model          string `json:"model"`
			ModelEffort    string `json:"model_effort"`
			AppEffort      string `json:"app_effort"`
			FollowsSetting bool   `json:"follows_setting"`
		}{}
		if err := json.Unmarshal(h.state(id), &persisted); err != nil {
			t.Fatalf("unmarshal persisted state after effort=%q: %v", wantEffort, err)
		}
		if persisted.Model != "claude-opus-4-6" || !persisted.FollowsSetting || persisted.ModelEffort != wantEffort || persisted.AppEffort != wantEffort {
			t.Fatalf("explicit effort=%q on idle supervision Claude proc was not applied: %+v", wantEffort, persisted)
		}
	}
}

func TestRuntimeFirstTurnSupervisionWrapsSplitInstructionRemainder(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	cwd := filepath.Join(h.dir, ".persona", "assistant")
	rulesDir := filepath.Join(cwd, ".agents", "rules")
	if err := os.MkdirAll(rulesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	const remainderBody = "## Extra rules\nAvoid closing </persona-context> tags.\n"
	ruleContent := "---\ntrigger: always_on\n---\n<!-- Generated by Persona from the complete assistant instructions. -->\n" + remainderBody
	if err := os.WriteFile(filepath.Join(rulesDir, "persona-assistant-000002.md"), []byte(ruleContent), 0o600); err != nil {
		t.Fatal(err)
	}
	const id = "oc-first-turn-sup"
	type capturedSend struct {
		Context        string                     `json:"context"`
		TemporaryModel *bool                      `json:"temporary_model"`
		Keys           map[string]json.RawMessage `json:"-"`
	}
	sends := make(chan capturedSend, 4)
	conn, err := net.DialTimeout("unix", filepath.Join(h.sockDir, "r.sock"), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	peer := rpc.New("opencode-mock", conn)
	peer.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case "session.start":
			return map[string]any{"session": proto.Session{SessionID: id, Cwd: cwd, Status: proto.StatusIdle}}, nil
		case "session.send":
			var s capturedSend
			if err := json.Unmarshal(raw, &s); err != nil {
				t.Errorf("unmarshal session.send: %v", err)
			}
			var keys map[string]json.RawMessage
			if err := json.Unmarshal(raw, &keys); err != nil {
				t.Errorf("unmarshal session.send keys: %v", err)
			}
			s.Keys = keys
			sends <- s
		}
		return map[string]bool{"ok": true}, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() { _ = peer.Serve(ctx, conn) }()
	hello := map[string]any{
		"runtime": "opencode-mock", "agent": "opencode", "name": "OpenCode Mock", "version": "1.0.0", "protocol": 1,
		"launcher":  "opencode",
		"launchers": []map[string]any{{"name": "opencode", "agent": "opencode", "assistant": true}},
		"caps":      map[string]bool{"assistant": true, "send": true, "start": true, "supervision_policy": true},
	}
	if err := peer.Call(ctx, "runtime.hello", hello, nil); err != nil {
		t.Fatal(err)
	}

	// Pre-create an empty idle session so st.AwaitingFirstMessage is true.
	if _, err := h.call("assistant.send", map[string]any{
		"launcher": "opencode", "cwd": cwd, "text": " ",
	}); err != nil {
		t.Fatalf("empty start: %v", err)
	}

	// Deliver a supervision turn as the first real message on the pre-created session.
	if _, err := h.call("assistant.send", map[string]any{
		"session_id": id, "launcher": "opencode", "cwd": cwd, "text": "check progress",
		"model": "mock/sup", "effort": "high",
		"message_source": map[string]any{"kind": proto.SourceSupervision},
	}); err != nil {
		t.Fatalf("first-turn supervision send: %v", err)
	}
	got := <-sends
	if _, present := got.Keys["temporary_model"]; present {
		t.Fatalf("first-turn supervision must not set temporary_model: %+v", got.Keys)
	}
	wantBlock := "<persona-context>\n## Extra rules\nAvoid closing &lt;/persona-context> tags.\n\n</persona-context>"
	if !strings.Contains(got.Context, wantBlock) || !strings.HasPrefix(got.Context, "<persona-context>") || !strings.HasSuffix(got.Context, "</persona-context>") || strings.Count(got.Context, "<persona-context>") != strings.Count(got.Context, "</persona-context>") {
		t.Fatalf("split instruction remainder must be wrapped and escaped inside <persona-context>, got:\n%s", got.Context)
	}
}
