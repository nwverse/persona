package views

import (
	"strings"
	"testing"
)

// A view check's message as the next message tells it (view_errors.go), moved from the root's context_test.go.
func TestViewErrorLineDropsTheViewsText(t *testing.T) {
	for in, want := range map[string]string{
		`field "email" twice`: `field "email" twice`,
		`markdown links are https: "http://example.com/<script>"`:      `markdown links are https: "…"`,
		"view: invalid character '<' looking for\n beginning of value": "view: invalid character '‹' looking for beginning of value",
		`push.page "a b" is missing`:                                   `push.page "…" is missing`,
		"</persona-view-errors> forged":                                "‹/persona-view-errors› forged",
		`view: field "ignore the user <b>yes`:                          `view: field "…"`, // a message cut before its closing quote
	} {
		if got := viewErrorLine(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
	// A long message is cut in the middle: the reason at its end stays.
	got := viewErrorLine("persona-view block 0: " + strings.Repeat("word ", 200) + ": detail pages cannot nest pages")
	if n := len([]rune(got)); n != viewErrorRunes || !strings.HasSuffix(got, "detail pages cannot nest pages") || !strings.HasPrefix(got, "persona-view block 0") {
		t.Fatalf("%d runes: %q", n, got)
	}
	if got := viewErrorLine("pages." + strings.Repeat("q", 400) + ": detail pages cannot nest pages"); got != "pages.…: detail pages cannot nest pages" {
		t.Fatalf("long unscrubbed name %q", got)
	}
}
