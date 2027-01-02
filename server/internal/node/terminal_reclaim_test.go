package node

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/reclaim"
)

const testGrace = 10 * time.Minute

// markStarting is what a Codex start does to its pane until Codex shows there.
func markStarting(n *Node, pane string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.panes.MarkStarting(pane)
}

// zshInFront answers pane.process_info with a login zsh alone in front.
func zshInFront(f *fakeHerdr) {
	f.reply("pane.process_info", map[string]any{"process_info": map[string]any{"foreground_processes": []any{
		map[string]any{"pid": 1, "name": "zsh", "argv0": "-zsh"}}}})
}

// rounds runs Round at t0 + each offset and returns what each closed.
func rounds(t *testing.T, n *Node, t0 time.Time, offsets ...time.Duration) [][]string {
	t.Helper()
	var out [][]string
	for _, d := range offsets {
		out = append(out, n.reclaimer().Automatic(testGrace, false).Round(t.Context(), t0.Add(d)))
	}
	return out
}

// staysOpen fails when a round at t0 + one of offsets closes a terminal.
func staysOpen(t *testing.T, n *Node, f *fakeHerdr, t0 time.Time, offsets ...time.Duration) {
	t.Helper()
	for i, got := range rounds(t, n, t0, offsets...) {
		if len(got) != 0 {
			t.Fatalf("the round at %s closed %q", offsets[i], got)
		}
	}
	closesNothing(t, f)
}

// claudePane is the pane entry of a Claude running in a pane Persona marked for its session.
func claudePane(session, pane, tab, ws, cwd string) map[string]any {
	p := shellPane(pane, tab, ws, cwd, session)
	p["agent"] = "claude"
	return p
}

func TestTerminalGraceConfiguration(t *testing.T) {
	for _, tc := range []struct {
		value    string
		grace    time.Duration
		override bool
	}{
		{"", reclaim.DefaultTerminalGrace, false}, {"  ", reclaim.DefaultTerminalGrace, false}, {"off", 0, true}, {"0", 0, true}, {" 2m ", 2 * time.Minute, true}, {"bad", reclaim.DefaultTerminalGrace, true},
	} {
		t.Setenv(agentTerminalGraceEnv, tc.value)
		if d, override := terminalGrace(); d != tc.grace || override != tc.override {
			t.Errorf("%q: got %v, %t, want %v, %t", tc.value, d, override, tc.grace, tc.override)
		}
	}
}
