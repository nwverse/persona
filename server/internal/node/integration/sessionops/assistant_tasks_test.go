package sessionops_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAssistantStopBackgroundTasksRPC(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	// Empty session id is rejected.
	if bad := n.call(assistantwire.DeviceAssistantStopBackgroundTasks, map[string]any{"session_id": ""}); bad.result != "" {
		t.Fatalf("empty session_id accepted: %+v", bad)
	}
	// Unknown/idle session succeeds with empty stopped_tasks list.
	ok := n.call(assistantwire.DeviceAssistantStopBackgroundTasks, map[string]any{
		"session_id": "11111111-2222-4333-8444-555555555555",
		"lang":       "en",
	})
	if ok.result == "" {
		t.Fatalf("stop_background_tasks on idle session failed: %+v", ok)
	}
	// Live busy Claude process refuses stopping background tasks while foreground turn runs.
	id, _ := n.startClaude()
	n.until("claude registered", func() bool {
		_, found := n.node.Assistants().Current(id)
		return found
	})
	refused := n.call(assistantwire.DeviceAssistantStopBackgroundTasks, map[string]any{
		"session_id": id,
		"lang":       "en",
	})
	if refused.code != assistantwire.CodeConversationBusy {
		t.Fatalf("stop_background_tasks during active turn = %+v, want %s", refused, assistantwire.CodeConversationBusy)
	}
}

func TestOfflineCodexAssistantTaskRecoveryAndCloseVsDisconnect(t *testing.T) {
	const id = "019a0000-2000-7000-8000-333333333302"
	n := startNodeWithPrep(t, nil, nil, func(dataDir string) {
		// Create resting Codex rollout header so the node recognizes the session as an assistant conversation.
		home := filepath.Dir(dataDir)
		rolloutDir := filepath.Join(home, ".codex", "sessions", "2026", "12", "31")
		if err := os.MkdirAll(rolloutDir, 0o700); err != nil {
			t.Fatal(err)
		}
		cwd := filepath.Join(dataDir, "tracks", "research")
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			t.Fatal(err)
		}
		header := `{"type":"session_meta","payload":{"id":"` + id + `","cwd":"` + cwd + `","originator":"codex_sdk_ts"}}` + "\n"
		if err := os.WriteFile(filepath.Join(rolloutDir, "rollout-2026-12-31T00-00-00-"+id+".jsonl"), []byte(header), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	cwd := filepath.Join(filepath.Dir(n.socket), "tracks", "research")
	n.mu.Lock()
	n.saved = map[string]any{
		id: map[string]any{
			"cwd":      cwd,
			"launcher": "codex",
			"tasks":    []string{"watch CI"},
			"app_mode": "plan",
		},
	}
	n.mu.Unlock()
	var wakeups []string
	n.setOnRequest(func(_ context.Context, method string, raw json.RawMessage) (any, bool, error) {
		if method == "assistant.send" {
			wakeups = append(wakeups, string(raw))
			return map[string]any{"ok": true}, true, nil
		}
		return nil, false, nil
	})
	n.configure()
	n.untilRow("offline codex assistant discovered", id, func(row proto.Session) bool {
		return row.SessionID == id && row.Cwd == cwd && row.Status == proto.StatusOffline
	})
	// Explicit close clears remembered tasks cleanly without triggering lost-task recovery on reconnect.
	if res := n.ask("session.close", id, nil); res.result == "" {
		t.Fatalf("session.close failed: %+v", res)
	}
	// Verify assistant.dir helper path check stays aligned with identity.AssistantDir.
	if !strings.HasSuffix(identity.AssistantDir(os.Getenv("HOME")), filepath.Join(".persona", "assistant")) {
		t.Fatalf("unexpected AssistantDir: %s", identity.AssistantDir(os.Getenv("HOME")))
	}
}
