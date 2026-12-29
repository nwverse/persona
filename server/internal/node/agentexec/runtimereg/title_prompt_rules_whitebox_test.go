package runtimereg

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// TestPaseoPromptTitle is the moved pure table from the node root package
// (runtimetitle_test.go). What Paseo 0.15.4 titles an agent with from its
// first prompt, as its create-agent-title.js answers for each (a lone surrogate
// half, which JavaScript keeps when its cut splits a pair, reaches Go as
// U+FFFD).
func TestPaseoPromptTitle(t *testing.T) {
	a := strings.Repeat
	for _, c := range []struct{ prompt, want string }{
		{"fix the build", "fix the build"},
		{"  \n\n  fix  the\tbuild  \n second line", "fix the build"},
		{`<persona-context kind="context" title="Project · App &quot;1.3&quot; · Background" url="">` + "\nbody\n</persona-context>\n\nfix it",
			`<persona-context kind="context" title="Project · App &quot;1`},
		{a("a", 59) + " b", a("a", 59)},
		{a("a", 60) + " b", a("a", 60)},
		{a("a", 59) + "\U0001F600tail", a("a", 59) + "\uFFFD"},
		{a("a", 58) + " \U0001F600b", a("a", 58) + " \uFFFD"},
		{a("修", 70), a("修", 60)},
		{"x\u3000 y\u0085z", "x y\u0085z"}, // JavaScript's white space is Go's but U+0085, with U+FEFF
		{"\uFEFFhello", "hello"},
		{"\r\n\r\nwindows line\r\nnext", "windows line"},
		{"   ", ""},
		{"", ""},
	} {
		if got := paseoPromptTitle(c.prompt); got != c.want {
			t.Errorf("%q: %q, want %q", c.prompt, got, c.want)
		}
	}
}

func TestTitleSourceDemotesNonPromptTitles(t *testing.T) {
	cases := []struct {
		name  string
		s     proto.Session
		first string
		want  proto.TitleSource
	}{
		{
			name:  "prompt derived stays prompt",
			s:     proto.Session{Title: "fix the login page", Cwd: "/w/app", TitleSource: proto.TitleSourcePrompt},
			first: "  fix  the\tlogin page\nand its tests",
			want:  proto.TitleSourcePrompt,
		},
		{
			name:  "folder fallback stays prompt",
			s:     proto.Session{Title: "app", Cwd: "/w/app", TitleSource: proto.TitleSourcePrompt},
			first: "fix the login page",
			want:  proto.TitleSourcePrompt,
		},
		{
			name:  "custom given title demotes to unknown",
			s:     proto.Session{Title: "Login page fix", Cwd: "/w/app", TitleSource: proto.TitleSourcePrompt},
			first: "fix the login page",
			want:  proto.TitleSourceUnknown,
		},
		{
			name:  "empty title demotes to unknown",
			s:     proto.Session{Title: "", Cwd: "/w/app", TitleSource: proto.TitleSourcePrompt},
			first: "fix the login page",
			want:  proto.TitleSourceUnknown,
		},
		{
			name:  "already manual provenance untouched",
			s:     proto.Session{Title: "Custom", Cwd: "/w/app", TitleSource: proto.TitleSourceManual},
			first: "fix the login page",
			want:  proto.TitleSourceManual,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.s
			TitleSource(&s, tc.first)
			if s.TitleSource != tc.want {
				t.Fatalf("TitleSource = %q, want %q", s.TitleSource, tc.want)
			}
		})
	}
}
