package kbtools

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestStripQuotedReplyKeepsOnlyNewText(t *testing.T) {
	in := "> Comment on the alarm:\n> the old alert used to fire nightly\n\nwhere is the alarm configured?"
	got := stripQuotedReply(in)
	if got != "where is the alarm configured?" {
		t.Fatalf("stripped query = %q", got)
	}
}

func TestStripQuotedReplyHandlesIndentedQuoteAndCRLF(t *testing.T) {
	in := "  > quoted line one\r\n  > quoted line two\r\nnew question"
	if got := stripQuotedReply(in); got != "new question" {
		t.Fatalf("stripped query = %q", got)
	}
}

func TestStripQuotedReplyFallsBackWhenAllQuoted(t *testing.T) {
	in := "> only a quoted reply"
	if got := stripQuotedReply(in); got != in {
		t.Fatalf("fallback = %q, want original %q", got, in)
	}
}

func TestStripQuotedReplyKeepsNonQuoteLines(t *testing.T) {
	in := "first line\nsecond line\n> quote\nthird line"
	got := stripQuotedReply(in)
	if got != "first line\nsecond line\nthird line" {
		t.Fatalf("stripped query = %q", got)
	}
}

func TestFocusRecallQuery(t *testing.T) {
	filler := strings.Repeat("Harbour crane certificate review finished. ", 20)
	for _, tc := range []struct{ name, in, want string }{
		{"short text is untouched", "orchard schedule\n- pump v1.2.3", "orchard schedule\n- pump v1.2.3"},
		{"question after a paste", filler + "\nWhere is the orchard irrigation schedule?", "Where is the orchard irrigation schedule?"},
		{"question before a paste", "Where is the orchard irrigation schedule?\n" + filler, "Where is the orchard irrigation schedule?"},
		{"cjk question", strings.Repeat("港口起重机证书复审完成。", 30) + "果园灌溉计划在哪里？", "果园灌溉计划在哪里？"}, // i18n-ignore: user input fixture
		{"version stays whole", filler + "\nDid release 1.2.30 change orchard irrigation?", "release 1.2.30 change"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := focusRecallQuery(tc.in)
			if len(tc.in) > recallQueryBytes && len(got) > recallQueryBytes || !utf8.ValidString(got) || !strings.Contains(got, tc.want) {
				t.Fatalf("focused to %d bytes: %q", len(got), got)
			}
		})
	}
	// One unbroken clause is cut between words, never inside an identifier.
	long := strings.Repeat("orchard-irrigation-", 13) + " ticket-123456789 " + strings.Repeat("schedule ", 20)
	if got := focusRecallQuery(long); len(got) > recallQueryBytes || strings.Contains(got, "ticket") && !strings.Contains(got, "ticket-123456789") {
		t.Fatalf("split identifier in %q", got)
	}
}
