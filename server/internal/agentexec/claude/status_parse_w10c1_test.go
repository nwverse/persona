package claude

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func statusW10Boxed(rows ...string) string {
	rule := strings.Repeat("─", 60)
	return strings.Join(rows, "\n") + "\n" + rule + "\n❯ \n" + rule + "\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n"
}

// none is the zero live state, used for "no status line".
var statusW10None proto.SessionLive

func TestParseClaudeStatus(t *testing.T) {
	cases := []struct {
		name   string
		screen string
		want   proto.SessionLive
	}{
		{"thinking", statusW10Boxed("✻ Frosting… (16m 15s · ↓ 22.8k tokens · thinking with xhigh effort)"),
			proto.SessionLive{Verb: "Frosting", ElapsedS: 975, TokensDown: 22800, Thinking: true}},
		{"thought", statusW10Boxed("✽ Frosting… (16m 17s · ↓ 23.1k tokens · thought for 1s)"),
			proto.SessionLive{Verb: "Frosting", ElapsedS: 977, TokensDown: 23100, ThoughtS: 1}},
		{"plain", statusW10Boxed("✢ Frosting… (16m 20s · ↓ 23.1k tokens)"),
			proto.SessionLive{Verb: "Frosting", ElapsedS: 980, TokensDown: 23100}},
		{"input tokens are not output", statusW10Boxed("· Frosting… (2s · ↑ 1.2k tokens)"), proto.SessionLive{Verb: "Frosting", ElapsedS: 2}},
		{"spinner ✳", statusW10Boxed("✳ Cogitating… (1m 5s · ↓ 900 tokens)"),
			proto.SessionLive{Verb: "Cogitating", ElapsedS: 65, TokensDown: 900}},
		{"spinner ✶, hours, M", statusW10Boxed("✶ Baking… (1h 2m 3s · ↓ 1.5M tokens)"),
			proto.SessionLive{Verb: "Baking", ElapsedS: 3723, TokensDown: 1500000}},
		{"spinner *, comma count", statusW10Boxed("* Brewing… (5s · ↓ 1,234 tokens)"),
			proto.SessionLive{Verb: "Brewing", ElapsedS: 5, TokensDown: 1234}},
		{"order changed, esc hint", statusW10Boxed("✻ Herding… (↓ 3.2k tokens · esc to interrupt · 12s)"),
			proto.SessionLive{Verb: "Herding", ElapsedS: 12, TokensDown: 3200}},
		{"only the hint", statusW10Boxed("✻ Herding… (esc to interrupt)"), proto.SessionLive{Verb: "Herding"}},
		{"no parenthesis yet", statusW10Boxed("✻ Herding…"), proto.SessionLive{Verb: "Herding"}},
		{"three dots", statusW10Boxed("✻ Herding... (3s)"), proto.SessionLive{Verb: "Herding", ElapsedS: 3}},
		{"tip and todos under it", statusW10Boxed("✻ Herding… (4s)", "  ⎿  Tip: something", "     ☐ a task", "",
			strings.Repeat(" ", 40)+"◎ /goal active (1h)"), proto.SessionLive{Verb: "Herding", ElapsedS: 4}},
		{"no status line", statusW10Boxed("⏺ Done.", "", "✻ Worked for 27m 30s"), statusW10None},
		{"reply right above the box", statusW10Boxed("✻ Herding… (4s)", "", "⏺ All done."), statusW10None},
		{"quoted in the reply", statusW10Boxed("⏺ It reads:", "", "  ✻ Frosting… (16m 15s · ↓ 22.8k tokens)", ""), statusW10None},
		{"quoted in the prompt", statusW10Boxed("❯ ✻ Frosting… (16m 15s · ↓ 22.8k tokens)"), statusW10None},
		{"one in the box is not above it", strings.Repeat("─", 60) + "\n✻ Frosting… (3s)\n" + strings.Repeat("─", 60) + "\n", statusW10None},
		{"not a parenthesis after the verb", statusW10Boxed("✻ Herding… and more"), statusW10None},
		{"empty", "", statusW10None},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := ParseStatus(c.screen)
			if ok != (c.want != statusW10None) || got != c.want {
				t.Fatalf("got %+v %v, want %+v", got, ok, c.want)
			}
		})
	}
}

func TestParseClaudeStatusRealScreens(t *testing.T) {
	for name, want := range map[string]proto.SessionLive{
		"working.txt":       {Verb: "Frosting", ElapsedS: 27*60 + 16, TokensDown: 41500},
		"todos.txt":         {Verb: "Frosting", ElapsedS: 3723, ThoughtS: 3},
		"done_quoted.txt":   statusW10None,
		"retry_429.txt":     {RetryError: "429 Synthetic rate limit for retry capture", RetryAttempt: 5, RetryMax: 10},
		"retry_500.txt":     {RetryError: "500 Synthetic upstream failure for retry capture", RetryAttempt: 4, RetryMax: 10},
		"retry_generic.txt": {RetryError: "API Error", RetryAttempt: 1, RetryMax: 10},
	} {
		b, err := os.ReadFile(filepath.Join("testdata", "claudestatus", name))
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := ParseStatus(string(b)); ok != (want != statusW10None) || got != want {
			t.Errorf("%s: got %+v %v, want %+v", name, got, ok, want)
		}
	}
}

func TestSameLiveIgnoresWhenItWasRead(t *testing.T) {
	a := &proto.SessionLive{Verb: "Frosting", ElapsedS: 3, At: "2026-01-02T03:04:05Z"}
	b := &proto.SessionLive{Verb: "Frosting", ElapsedS: 3, At: "2026-01-02T03:04:06Z"}
	c := &proto.SessionLive{Verb: "Frosting", ElapsedS: 4, At: "2026-01-02T03:04:06Z"}
	if !SameLive(a, b) || SameLive(a, c) || SameLive(a, nil) || !SameLive(nil, nil) {
		t.Fatal("sameLive")
	}
}
