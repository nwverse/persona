package node

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
)

// Pure Claude startup screen and key classifier tests live next to the
// classifiers in agentexec/claude (trust_test.go, readyscreen_test.go).

func TestValidID(t *testing.T) {
	for _, id := range []string{"0f5b2c1e-9a44-4b8f-9c31-2f4f1f4b8e11", "abcdef12", "ABCDEF0123"} {
		if !validID(id) {
			t.Fatalf("%q should be valid", id)
		}
	}
	for _, id := range []string{"", "short", "abcdefgh", "../../etc/passwd", "abc def", strings.Repeat("a", 65)} {
		if validID(id) {
			t.Fatalf("%q should be rejected", id)
		}
	}
}

func TestNewUUIDShape(t *testing.T) {
	id := newUUID()
	if !validID(id) {
		t.Fatalf("uuid %q is not a valid id", id)
	}
	if len(id) != 36 || id[14] != '4' {
		t.Fatalf("not a v4 uuid: %q", id)
	}
	if newUUID() == id {
		t.Fatal("uuids must not repeat")
	}
}

// A layout change alone (panes swapped, a shell pane before an agent closed) moves only pane_index: it is pushed, and
// an index of 0 is not the same as none.
func TestListKeySeesPaneIndex(t *testing.T) {
	at := func(i int) *int { return &i }
	base := proto.Session{SessionID: "s1", Status: proto.StatusIdle, Title: "t", SlotID: "w1:t1",
		UpdatedAt: time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)}
	none, zero, one, zeroAgain := base, base, base, base
	zero.PaneIndex, one.PaneIndex, zeroAgain.PaneIndex = at(0), at(1), at(0)
	key := func(s proto.Session) string { return listKey([]proto.Session{s}) }
	if key(none) == key(zero) {
		t.Fatal("absent and 0 must differ (a shell pane before the agent closed)")
	}
	if key(zero) == key(one) {
		t.Fatal("an index-only change must be pushed (panes swapped)")
	}
	if key(zero) != key(zeroAgain) {
		t.Fatal("the same index is no change")
	}
}

func TestLastLines(t *testing.T) {
	if got := lastLines("a\nb\nc\nd\n", 2); got != "c\nd" {
		t.Fatalf("got %q", got)
	}
	if got := lastLines("only", 5); got != "only" {
		t.Fatalf("got %q", got)
	}
}

func TestParseClaudeVersion(t *testing.T) {
	for out, want := range map[string]string{
		"2.1.309 (Claude Code)\n": "2.1.309",
		"[oh-my-zsh] autojump not found. Please install it first.\n2.1.303 (Claude Code)\n": "2.1.303",
		"-----\n  欢迎使用 开发机\n║ 1.2.3 is not this ║\n2.1.304 (Claude Code)":                   "2.1.304",
		"zsh: command not found: claude": "",
		"\x1b]1337;RemoteHost=me@box\x07\x1b]1337;ShellIntegrationVersion=14;shell=zsh\x072.1.283 (Claude Code)\n": "2.1.283",
		"\x1b[31mERROR\x1b[39m: gitstatus failed\n\x1b[32m2.1.300\x1b[39m (Claude Code)":                           "2.1.300",
	} {
		if got := nodekit.ParseClaudeVersion(out); got != want {
			t.Errorf("%q: %q, want %q", out, got, want)
		}
	}
}
