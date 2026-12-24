package assistantwire

import (
	"strings"
	"testing"
	"unicode"
)

// gateTexts are error lines each classifier takes, near misses, and ordinary last words: every one is read both through
// the classifier (its literal check first) and by its pattern alone.
var gateTexts = []string{
	"",
	" ",
	"All tests pass.",
	"The plan is ready for review.",
	"You've hit your session limit · resets 4:20pm (Asia/Shanghai)",
	"You’ve hit your weekly limit · resets Sep 28, 4pm",
	"  You've hit your Opus limit · resets 9pm\n",
	"You've hit your target of 90%. Next, the rate limit",
	"you've hit your session limit",
	"Individual quota reached",
	"⚠️ RESOURCE_EXHAUSTED (code 429): Third-party quota reached for this model",
	"RESOURCE_EXHAUSTED: Individual quota reached",
	"The individual quota reached its end, the reply says",
	"Prompt is too long",
	"prompt is too long.",
	"PROMPT IS TOO LONG · automatic compaction failed: no summary",
	"Prompt iſ too long",
	"Prompt is too long means your request exceeds the model window.",
	"mediaResolve: request inline media budget exceeded: 26214400 > 25165824",
	"pre-invocation hook: media: resolving message[3] media: mediaResolve: request media exceeds limit 25165824",
	"Resolving message[12] media: MEDIARESOLVE: inline media budget exceeded",
	"Request inline media budget exceeded",
	"API Error: mediaResolve: inline media budget exceeded",
	"API 错误：request inline media budget exceeded by 3 MiB", // i18n-ignore: hub notice prefix
	"The reply quotes mediaResolve: inline media budget exceeded",
	"request media exceeds limit 25165824",
	"request media exceeds limit",
	"Media library updated; resolve the remaining conflicts.",
	"The 'gpt-5' model is not supported when using Codex with a ChatGPT account.",
	"The 'x' model is not supported when using this\naccount",
	"the 'x' model is not supported when using y",
	"plans, reviews and merges",
	"Ready to merge.",
}

// The literal checks only keep texts that cannot match away from the patterns: each classifier answers as its pattern
// alone does, on the line and on the line after other words.
func TestClassifierGatesAnswerAsTheirPatterns(t *testing.T) {
	trimmed := func(s string) string { return strings.TrimSpace(s) }
	canonicalMedia := func(s string) string {
		s = strings.TrimSpace(s)
		if rest, ok := strings.CutPrefix(s, "API Error:"); ok {
			return strings.TrimSpace(rest)
		} else if rest, ok := strings.CutPrefix(s, "API 错误："); ok { // i18n-ignore: hub notice prefix
			return strings.TrimSpace(rest)
		}
		return s
	}
	for _, c := range []struct {
		name string
		got  func(string) bool
		want func(string) bool
	}{
		{"UsageLimitText", UsageLimitText, func(s string) bool {
			return usageLimitLine().MatchString(trimmed(s)) || GatewayQuotaText(s) || agyQuotaLine().MatchString(trimmed(s))
		}},
		{"AgyQuotaText", AgyQuotaText, func(s string) bool { return agyQuotaLine().MatchString(trimmed(s)) }},
		{"ContextTooLongCanonicalLine", ContextTooLongCanonicalLine, func(s string) bool {
			return contextTooLongCanonicalLineRe().MatchString(trimmed(s))
		}},
		{"InlineMediaBudgetErrorText", InlineMediaBudgetErrorText, func(s string) bool {
			return inlineMediaBudgetRe().MatchString(trimmed(s))
		}},
		{"InlineMediaBudgetCanonicalLine", InlineMediaBudgetCanonicalLine, func(s string) bool {
			return inlineMediaBudgetCanonicalLineRe().MatchString(canonicalMedia(s))
		}},
		{"unsupportedAccountModel", func(s string) bool {
			return strings.HasPrefix(s, "The '") && unsupportedAccountModel().MatchString(s)
		}, func(s string) bool { return unsupportedAccountModel().MatchString(s) }},
	} {
		matched := 0
		for _, text := range gateTexts {
			for _, s := range []string{text, "Summary: " + text, strings.ToUpper(text), strings.ToLower(text)} {
				want := c.want(s)
				if got := c.got(s); got != want {
					t.Errorf("%s(%q) = %v, its pattern says %v", c.name, s, got, want)
				}
				if want {
					matched++
				}
			}
		}
		if matched == 0 {
			t.Errorf("%s: no text of the corpus matches, so the check proves nothing", c.name)
		}
	}
}

// The checks by first letter read one byte, so the letters must fold only to their ASCII capitals: a pattern under (?i)
// takes every rune of a letter's fold orbit ("s" is also U+017F).
func TestGateLettersFoldWithinASCII(t *testing.T) {
	for _, r := range "prmedia" {
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f >= 0x80 {
				t.Errorf("%q folds to %q, which a byte check misses", r, f)
			}
		}
	}
}

// BenchmarkCutOff: CutOff on an agent's ordinary last words, as the manager asks it of every session of a list round.
func BenchmarkCutOff(b *testing.B) {
	text := strings.Repeat("the last words of the turn ", 8)
	b.ReportAllocs()
	for b.Loop() {
		if CutOff(text) {
			b.Fatal("ordinary words read as a cut-off turn")
		}
	}
}
