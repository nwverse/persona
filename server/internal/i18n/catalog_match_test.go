package i18n

import (
	"strings"
	"testing"
)

// A text is matched to the catalog string it is worded as, in each language, and only when it is all of it.
func TestCatalogMatcherReadsWholeStrings(t *testing.T) {
	m := NewCatalogMatcher(func(key string) bool { return strings.HasPrefix(key, "assistant-reports.verdict_take_to_agent") })
	for _, l := range Langs {
		text := T(l, "assistant-reports.verdict_take_to_agent", Args{"option": "Ship it behind a flag first\nthen widen it"})
		if got := m.Key(text); got != "assistant-reports.verdict_take_to_agent" {
			t.Errorf("%s: %q matched %q", l, text, got)
		}
		for _, other := range []string{text + " And the tests.", "Also: " + text, strings.SplitN(text, "\n", 2)[0], ""} {
			if got := m.Key(other); got != "" {
				t.Errorf("%s: %q matched %q, want none", l, other, got)
			}
		}
	}
}

// A text one of the strings words is put in another language with its values as they were, their punctuation included;
// any other text stays.
func TestCatalogMatcherWordsATextInALanguage(t *testing.T) {
	m := NewCatalogMatcher(func(key string) bool { return strings.HasPrefix(key, "node-orca.") })
	args := Args{"name": Verbatim("Digest: v2."), "why": Verbatim("It said “no {name}”.\nTwice.")}
	for _, from := range Langs {
		for _, to := range Langs {
			if got, want := m.Text(to, T(from, "node-orca.run_not_started_why", args)), T(to, "node-orca.run_not_started_why", args); got != want {
				t.Errorf("%s to %s: %q, want %q", from, to, got, want)
			}
		}
	}
	for _, other := range []string{"", "Digest", T(Default, "node-orca.memory_updated") + "!"} {
		if got := m.Text(En, other); got != other {
			t.Errorf("%q became %q", other, got)
		}
	}
}
