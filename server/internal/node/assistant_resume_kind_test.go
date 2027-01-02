//go:build !node_shard || node_assistant

package node

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
)

const (
	claudeKindLauncher = "ccx_kind"
	codexKindLauncher  = "cx_kind"
	claudeConversation = "5d0c1a52-3f0e-4b8a-9a51-6f2b7c9e0d14"
)

// kindTestNode is a node with a Codex thread (testThread) and a Claude transcript (claudeConversation) on disk.
func kindTestNode(t *testing.T) *Node {
	t.Helper()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	n := codexTestNode(t)
	probedLaunchers(t, map[string]string{claudeKindLauncher: "claude", codexKindLauncher: "codex", "codex": "codex"})
	rollouts := filepath.Join(n.home, ".codex", "sessions", "2026", "11", "05")
	projects := filepath.Join(n.home, ".claude", "projects", "-assistant")
	for _, d := range []string{rollouts, projects} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	rollout := filepath.Join(rollouts, "rollout-2026-11-05T19-12-28-"+testThread+".jsonl")
	if err := os.WriteFile(rollout, []byte(`{"type":"session_meta","payload":{"id":"`+testThread+`"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projects, claudeConversation+".jsonl"), []byte(`{"type":"user"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return n
}

// A conversation resumes on the kind of agent it was started on, whatever kind the launcher asked for runs: the
// main conversation follows "Model Settings › Main Chat" on every message, and a Codex main conversation with the setting moved
// to a Claude launcher failed every message on `claude --resume <thread>` (2026-11-05).
func TestAssistantResumeLauncherKeepsTheConversationsAgent(t *testing.T) {
	n := kindTestNode(t)
	for _, c := range []struct {
		name, id, asked, own string
		want                 string
		switched             bool
	}{
		{"codex thread, claude launcher asked: its own codex launcher", testThread, claudeKindLauncher, codexKindLauncher, codexKindLauncher, true},
		{"codex thread whose own was overwritten by a failed start: plain codex", testThread, claudeKindLauncher, claudeKindLauncher, "codex", true},
		{"codex thread, nothing remembered: plain codex", testThread, "claude", "", "codex", true},
		{"codex thread, another codex launcher: as asked", testThread, "codex", codexKindLauncher, "codex", false},
		{"claude transcript, codex launcher asked: its own claude launcher", claudeConversation, codexKindLauncher, claudeKindLauncher, claudeKindLauncher, true},
		{"claude transcript, nothing remembered: plain claude", claudeConversation, codexKindLauncher, "", "claude", true},
		{"claude transcript, another claude launcher: as asked", claudeConversation, claudeKindLauncher, "claude", claudeKindLauncher, false},
		{"no transcript yet: as asked", "8f7e6d5c-4b3a-4291-8f7e-6d5c4b3a2910", codexKindLauncher, claudeKindLauncher, codexKindLauncher, false},
		{"no launcher asked: its own as before", testThread, "", claudeKindLauncher, "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, switched, err := n.assistantResumeLauncher(context.Background(), c.id, c.asked, recordtest.View(t, c.id, recordtest.Row{Launcher: c.own}))
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want || switched != c.switched {
				t.Fatalf("assistantResumeLauncher = %q, %v; want %q, %v", got, switched, c.want, c.switched)
			}
		})
	}
}
