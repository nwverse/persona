package node

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
)

// keptByAQuestion has n start in w1 and stop on a startup question, so the tab w1:p2 is kept (shell_waiting).
func keptByAQuestion(t *testing.T, n *Node, f *fakeHerdr, home string) {
	t.Helper()
	watchShell(n)
	n.shellAsk = 300 * time.Millisecond
	newShellTab(f, "zsh")
	f.setScreen("w1:p2", "[oh-my-zsh] Would you like to update? [Y/n] ")
	if _, err := request(t, n, "session.start", map[string]any{"cwd": home, "workspace_id": "w1", "launcher": "claude"}); runtimeextras.RPCCode(err) != proto.CodeShellWaiting {
		t.Fatalf("start: %v", err)
	}
}

// Remedying input (#2570) goes only into a failed start's kept tab while idle, with bounded length and key count.
func TestStartKeysGoOnlyIntoAKeptTab(t *testing.T) {
	useSignedInClaudeProbe(t)
	withPaneShell(t, "/bin/zsh")
	n, f, home := herdrNode(t)
	withStartWaits(n, time.Minute, time.Minute)
	keptByAQuestion(t, n, f, home)
	if _, err := request(t, n, "start.keys", map[string]any{"pane": "w1:p2", "text": "n", "keys": []string{"enter"}}); err != nil {
		t.Fatal(err)
	}
	if got := f.trace("pane.send_text", "pane.send_keys"); len(got) != 2 ||
		got[0] != call("pane.send_text", map[string]any{"pane_id": "w1:p2", "text": "n"}) ||
		got[1] != call("pane.send_keys", map[string]any{"pane_id": "w1:p2", "keys": []string{"enter"}}) {
		t.Errorf("typed %v", got)
	}
	for _, tc := range []struct {
		name, code string
		params     map[string]any
	}{
		{"another pane", "start_tab_gone", map[string]any{"pane": "w1:p9", "keys": []string{"y"}}},
		{"a long text", "too_large", map[string]any{"pane": "w1:p2", "text": strings.Repeat("y", 33)}},
		{"too many keys", "too_large", map[string]any{"pane": "w1:p2", "keys": []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"}}},
	} {
		if _, err := request(t, n, "start.keys", tc.params); runtimeextras.RPCCode(err) != tc.code {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	seedLiveAgent(n, "later", host.Agent{Agent: "claude", PaneID: "w1:p2"}) // an agent came up there after all
	if _, err := request(t, n, "start.keys", map[string]any{"pane": "w1:p2", "keys": []string{"y"}}); runtimeextras.RPCCode(err) != "start_tab_gone" {
		t.Errorf("typed into an agent's pane: %v", err)
	}
}

// A start with in_pane reuses that kept tab, refreshes its persona_tab mark, and unkeeps it; any other pane opens a new tab.
func TestStartInAKeptTab(t *testing.T) {
	useSignedInClaudeProbe(t)
	withPaneShell(t, "/bin/zsh")
	n, f, home := herdrNode(t)
	withStartWaits(n, time.Second, time.Minute)
	keptByAQuestion(t, n, f, home)
	f.setScreen("w1:p2", "[oh-my-zsh] Would you like to update? [Y/n] n\n% ") // answered
	n.shellQuiet = 200 * time.Millisecond
	_, _ = request(t, n, "session.start", map[string]any{"cwd": home, "workspace_id": "w1", "launcher": "claude", "in_pane": "w1:p2"})
	if got := f.trace("tab.create"); len(got) != 1 {
		t.Errorf("opened another tab: %v", got)
	}
	if got := sent(f, "w1:p2"); len(got) != 1 {
		t.Errorf("typed %q into the kept tab", got)
	}
	if marks := f.trace("pane.report_metadata"); len(marks) != 2 || marks[0] == marks[1] || !strings.Contains(marks[1], `"pane_id":"w1:p2"`) {
		t.Errorf("kept tab persona_tab not refreshed for retry: %v", marks)
	}
	n.mu.Lock()
	kept := n.sessionLaunch.Kept("w1:p2")
	n.mu.Unlock()
	if kept {
		t.Error("still kept after a start took it over")
	}
	_, _ = request(t, n, "session.start", map[string]any{"cwd": home, "workspace_id": "w1", "launcher": "claude", "in_pane": "w1:p7"})
	if got := f.trace("tab.create"); len(got) != 2 {
		t.Errorf("a pane that is not kept: tabs %v", got)
	}
}
