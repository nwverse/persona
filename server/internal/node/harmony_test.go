package node

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
)

func TestHarmonyCodexUnderShell(t *testing.T) {
	// tool -> command shell -> Codex -> pane shell -> herdr
	for _, tc := range []struct {
		name string
		line []int
		want bool
	}{
		{"pane", []int{50, 40, 30, 20, 10}, true},
		{"outside", []int{50, 40, 30, 10}, false},
		{"plain shell", []int{50, 40, 20, 10}, false},
		{"another server", []int{50, 40, 30, 20, 11}, false},
		{"unreadable parent", []int{50, 40, 30, 20}, false},
		{"Codex above shell", []int{50, 20, 10, 30}, false},
		{"no kernel peer", nil, false},
	} {
		isCodex := func(pid int) bool { return pid == 30 }
		if got := codexUnderShell(tc.line, 20, 10, []int{99}, isCodex); got != tc.want {
			t.Errorf("%s = %t", tc.name, got)
		}
		if codexUnderShell(tc.line, 20, 10, []int{99, 20}, isCodex) {
			t.Errorf("%s accepted node ancestor", tc.name)
		}
	}
}

func TestHarmonyCodexCaller(t *testing.T) {
	const thread = "01a22c63-1111-7111-8111-111111111111"
	const other = "01a22c63-2222-7222-8222-222222222222"
	const pane = "w1:p1"
	n := &Node{hosts: herdrHosts(&herdr.Client{}), agents: map[string]host.Agent{
		thread: {Agent: "codex", PaneID: pane},
	}}
	n.codices = newCodexRegistry()
	n.codices.threads[thread] = codexSource{thread: thread, home: t.TempDir()}
	for _, tc := range []struct {
		pane, thread, claim string
		verified            bool
		want                string
	}{
		{pane, thread, thread, true, thread},
		{"", thread, "", true, thread},
		{pane, thread, "", false, ""},
		{pane, other, "", true, ""},
		{pane, thread, other, true, ""},
		{"w1:p2", thread, "", true, ""},
	} {
		got := n.harmonyCodexCaller(tc.pane, tc.thread, tc.claim, func(p string) bool { return p == pane && tc.verified })
		if got != tc.want {
			t.Errorf("%+v: got %q", tc, got)
		}
	}
	if id := n.harmonyCodexCaller(pane, thread, "", func(string) bool {
		delete(n.agents, thread)
		return true
	}); id != "" {
		t.Fatal("accepted a stale pane")
	}
}

func TestHarmonyCodexExecutableIdentity(t *testing.T) {
	install := filepath.Join(t.TempDir(), "codex")
	impostor := filepath.Join(t.TempDir(), "codex")
	for _, path := range []string{install, impostor} {
		if err := os.WriteFile(path, []byte("fixture"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	info, err := os.Stat(install)
	if err != nil {
		t.Fatal(err)
	}
	if !sameCodexFile(info, install) || sameCodexFile(info, impostor) || sameCodexFile(info, "") {
		t.Fatal("require the installed executable even with identical names")
	}
}
