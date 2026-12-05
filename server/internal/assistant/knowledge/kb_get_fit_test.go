package knowledge

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/prompts"
)

// kb_get's bounds on what it hands the model (#7316, kb_get_fit.go), moved from the root package (#22701). The root's
// kb_get tool, which folds a project's people and fits its result with these, is tested there (kb_tools_test.go).

// At the ceiling a result is left as it is; one token past it, it is cut, and what is kept and left out add up to it.
func TestFitKBGetAtTheCeiling(t *testing.T) {
	line := strings.Repeat("中", 78) + "aaaa\n" // 100 tokens
	at := strings.Repeat(line, GetMaxTokens/100)
	if EstTokens(at) != GetMaxTokens || FitKBGet(at, "/data/x") != at {
		t.Fatalf("%d tokens, at the ceiling, changed", EstTokens(at))
	}
	over := at + "a"
	got := FitKBGet(over, "/data/x")
	kept, _, ok := strings.Cut(got, "[kb_get cut here")
	if !ok || !strings.HasPrefix(over, kept) || len(kept)%len(line) != 0 {
		t.Fatalf("one past the ceiling:\n%.300s", got)
	}
	rest := over[len(kept):]
	if !strings.HasSuffix(got, prompts.RenderKBGetCut(prompts.KBGetCut{Chars: utf8.RuneCountInString(rest), Tokens: EstTokens(rest), Path: "/data/x"})+"\n") {
		t.Errorf("cut line:\n%s", got[len(kept):])
	}
	if EstTokens(got) > GetMaxTokens {
		t.Errorf("%d tokens after the cut", EstTokens(got))
	}
	// One line past the ceiling: cut inside it, at a character.
	long := strings.Repeat("中", GetMaxTokens+10)
	if got := FitKBGet(long, "/data/x"); !utf8.ValidString(got) || EstTokens(got) > GetMaxTokens {
		t.Errorf("one long line: %d tokens", EstTokens(got))
	}
	// A long line early (a one-paragraph summary.md) is cut inside, not dropped whole for the line before it: the result
	// keeps nearly the whole budget, and the cut line starts a line of its own.
	early := "Path: /data/x\n\nmeta.json:\n{}\n\nsummary.md:\n" + strings.Repeat("中文字", 10000) + "\n" + strings.Repeat(line, 50)
	got = FitKBGet(early, "/data/x")
	kept, _, ok = strings.Cut(got, "[kb_get cut here")
	if !ok || !utf8.ValidString(got) || !strings.HasSuffix(kept, "\n") || !strings.HasPrefix(early, strings.TrimSuffix(kept, "\n")) {
		t.Fatalf("a long line early:\n%.300s", got)
	}
	rest = early[len(kept)-1:]
	if !strings.HasSuffix(got, prompts.RenderKBGetCut(prompts.KBGetCut{Chars: utf8.RuneCountInString(rest), Tokens: EstTokens(rest), Path: "/data/x"})+"\n") {
		t.Errorf("cut line:\n%s", got[len(kept):])
	}
	if n := EstTokens(got); n > GetMaxTokens || n < GetMaxTokens-GetCutReserve-10 {
		t.Errorf("a long line early: %d tokens after the cut", n)
	}
}

// The estimate counts a CJK character as 1.25 tokens and two ASCII bytes as one, rounding up, so a CJK result is not
// taken for a third of its size.
func TestEstTokensCountsCJK(t *testing.T) {
	for s, want := range map[string]int{
		"": 0, "a": 1, "ab": 1, "abc": 2, "中": 2, "中文": 3, "ab中": 3, "「项目」": 5, "周五灰度 ok": 7,
		strings.Repeat("知", 10000): 12500, strings.Repeat("x", 10000): 5000,
		`    "lark-7000000000000000000",` + "\n": 16,
	} {
		if got := EstTokens(s); got != want {
			t.Errorf("estTokens(%.20q) = %d, want %d", s, got, want)
		}
	}
}
