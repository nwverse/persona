package admissionline

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

// scopeSecret has the punctuation and the words a sentence of the line has, so that no cut inside the list is enough.
const scopeSecret = "Secret. Active: one, two; 2 working sessions"

// ownerSentences are every form of the owner's sentence in lang whose list names scopeSecret.
func ownerSentences(lang i18n.Lang) map[string]string {
	args := func(count, limit int, occupants ...ProcsOccupant) i18n.Args {
		out := i18n.Args{"count": count, "limit": limit, ProcsArgSource: ProcsSourceSessions}
		AttachProcsOccupants(out, occupants, 1)
		return out
	}
	secret, main := NewProcsOccupant("secret-id", scopeSecret, false), NewProcsOccupant("main-id", "", true)
	return map[string]string{
		"one":       FormatProcsText(lang, args(1, 7, secret)),
		"several":   FormatProcsText(lang, args(3, 7, main, secret, NewPrivateSpaceProcsOccupant())),
		"limit one": FormatProcsText(lang, args(2, 1, main, secret)),
		"stored":    FormatProcsText(lang, storedArgs(args(12, 7, secret))),
		"log":       FormatLogReasonText(lang, Message(ProcsKey, args(2, 7, secret))),
	}
}

// storedArgs is args as a plan row gives them back.
func storedArgs(args i18n.Args) i18n.Args {
	raw, _ := json.Marshal(args)
	out := i18n.Args{}
	_ = json.Unmarshal(raw, &out)
	return out
}

func TestScopeProcsTextLeavesOnlyTheLimit(t *testing.T) {
	for _, lang := range i18n.Langs {
		for form, sentence := range ownerSentences(lang) {
			for wrap, text := range map[string]string{
				"bare":    sentence,
				"refused": i18n.T(lang, "assistant-tasks.admission_refused", i18n.Args{"machine": "Busy", "reason": sentence, "recommend": " Recommended."}),
				"queued":  i18n.T(lang, "assistant-tasks.admission_queued", i18n.Args{"reason": sentence}),
				"reroute": i18n.T(lang, "assistant-tasks.admission_reroute", i18n.Args{"from": "A", "to": "B", "reason": sentence}),
				"why":     "needed (" + sentence + ")",
				"clipped": string([]rune(sentence)[:len([]rune(sentence))-4]),
			} {
				got := ScopeProcsText(text)
				for _, word := range []string{"Secret", "secret-id", "one, two", "main-id", i18n.T(lang, "assistant-tasks.admission_procs_main_chat"), "12"} {
					if strings.Contains(got, word) {
						t.Errorf("%s %s %s: %q is left in %q", lang, form, wrap, word, got)
					}
				}
				if got == text || !strings.Contains(got, "7") && !strings.Contains(got, "1") {
					t.Errorf("%s %s %s: the limit must stay: %q", lang, form, wrap, got)
				}
				if again := ScopeProcsText(got); again != got {
					t.Errorf("%s %s %s: redacted twice: %q, then %q", lang, form, wrap, got, again)
				}
			}
		}
		fallback := FormatProcsText(lang, i18n.Args{"count": 21, "limit": 20, ProcsArgSource: ProcsSourceFallback})
		want, _ := FormatScopedProcsText(lang, i18n.Args{"limit": 20, ProcsArgSource: ProcsSourceFallback})
		if got := ScopeProcsText(fallback); got != want {
			t.Errorf("%s: the process-count reading: %q, want %q", lang, got, want)
		}
	}
}

func TestScopeProcsTextKeepsTheRest(t *testing.T) {
	sentence := ownerSentences(i18n.En)["one"]
	got := ScopeProcsText("first line\nplacement wait: Hub: " + sentence + "\nlast line")
	if got != "first line\nplacement wait: Hub: Working sessions are already at their limit of 7.\nlast line" {
		t.Errorf("only the line with the list is cut: %q", got)
	}
	for _, text := range []string{"", "Active: me", "Load 9 exceeds 8 cores × 1.", `{"a":1}`, `[not json`, "3 working sessions"} {
		if got := ScopeProcsText(text); got != text {
			t.Errorf("%q has no such sentence, got %q", text, got)
		}
	}
}

func TestScopeProcsAnswerRedactsArgumentsAndStrings(t *testing.T) {
	sentence := ownerSentences(i18n.ZhHans)["several"]
	nested, _ := json.Marshal(map[string]any{"reason": sentence})
	answer, err := json.Marshal(map[string]any{
		"id": "plan", "version": json.Number("12345678901234567890"),
		"queue":   map[string]any{"key": ProcsKey, "reason": sentence, "attempt": 3},
		"text":    string(nested),
		"hits":    []any{map[string]any{"key": ProcsKey, "args": map[string]any{"count": 3, "limit": 7, "sessions": []string{scopeSecret}}}},
		"reading": map[string]any{"count": 3, "limit": 7, "source": ProcsSourceSessions, "session_ids": []string{"secret-id"}, "main_session": "main-id"},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := ScopeProcsAnswer(append(answer, '\n'))
	if !json.Valid(got) || got[len(got)-1] != '\n' {
		t.Fatalf("the answer stays one JSON value with its line's end: %q", got)
	}
	for _, word := range []string{"Secret", "secret-id", "main-id", `"count"`, `"sessions"`} {
		if strings.Contains(string(got), word) {
			t.Errorf("%q is left: %s", word, got)
		}
	}
	for _, kept := range []string{`"args":{"limit":7}`, `"reading":{"limit":7}`, `"attempt":3`, "12345678901234567890", ProcsKey} {
		if !strings.Contains(string(got), kept) {
			t.Errorf("%q is gone: %s", kept, got)
		}
	}
}

func TestScopeProcsAnswerLeavesOtherAnswersAlone(t *testing.T) {
	for _, answer := range []string{"", `{"b":1, "a":2}`, `{"claude_procs":3,"b":{"source":"claude_procs"},"a":1}`, `{"key":"` + ProcsKey + `","args":{"limit":"2"}}`, "not json"} {
		if got := string(ScopeProcsAnswer([]byte(answer))); got != answer {
			t.Errorf("%s: the same bytes, got %s", answer, got)
		}
	}
	// What is no single JSON value is still no way around it.
	broken := `{"reason":"` + ownerSentences(i18n.En)["one"]
	if got := string(ScopeProcsAnswer([]byte(broken))); strings.Contains(got, "Secret") {
		t.Errorf("a broken answer: %s", got)
	}
}
