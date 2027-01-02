//go:build !windows

package sessionops_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

func TestCursorTerminal1MRefusesWithoutConfirmedMetadata(t *testing.T) {
	n := startNode(t, nil)
	h := n.listenTerminal()

	bin := t.TempDir()
	fakeexe.Write(t, filepath.Join(bin, "cursor-agent"), `#!/bin/sh
case "$1" in
  models)
    printf 'gemini-4-argon - Gemini Argon\ngemini-4-argon-high - Gemini Argon High\n'
    ;;
  acp)
    exit 1
    ;;
  *)
    exit 0
    ;;
esac
`)
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH")+":/usr/bin:/bin")
	cwd := filepath.Join(os.Getenv("HOME"), "cursor-1m-refuse-proj")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}

	got := n.call("session.start", map[string]any{
		"launcher": "cursor",
		"cwd":      cwd,
		"model":    "gemini-4-argon[1m]",
		"effort":   "high",
		"prompt":   "hello",
	})
	if got.code != "cursor_1m_terminal_unavailable" {
		t.Fatalf("session.start explicit [1m] without ACP metadata = %+v, want refusal code cursor_1m_terminal_unavailable", got)
	}
	if !strings.Contains(strings.ToLower(got.message), "1m") {
		t.Fatalf("refusal message should explain 1M terminal refusal, got: %q", got.message)
	}
	for _, m := range h.got() {
		if m == "tab.new" || m == "pane.new" || m == "pane.send_input" {
			t.Fatalf("refused [1m] terminal start must not open a pane or send input, saw herdr call %q", m)
		}
	}
}
