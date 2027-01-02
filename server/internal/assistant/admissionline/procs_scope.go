package admissionline

import (
	"bytes"
	"encoding/json"
	"io"
	"regexp"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/i18n"
)

// An admission_procs refusal is written once, for the owner, and then repeated by everything that explains a waiting or
// failed task: the plan's queue, placement and reroute, its why, the to-do's start error, receipts, journeys and traces.
// What a reader other than the owner gets of it is decided here, on the finished text or JSON, so a field that repeats
// the sentence later, and a row stored before, are covered without being listed.

// procsSentence is one owner sentence of the concurrency line in one language, with the occupants that follow it.
type procsSentence struct {
	lang   i18n.Lang
	source string
	probe  string // words every rendering of it has, looked for before the pattern runs
	re     *regexp.Regexp
}

// procsSentences are the owner sentences in every language: a stored row keeps the language it was written in.
var procsSentences = sync.OnceValue(func() []procsSentence {
	const stop = ".\u3002" // i18n-ignore: the full stops the templates end with
	var out []procsSentence
	for _, lang := range i18n.Langs {
		list, _, _ := strings.Cut(i18n.T(lang, "assistant-tasks.admission_procs_active_list"), "{items}")
		// A label never has a line break (clipProcsLabel) but may have any other character, so the list ends with its line.
		tail := `[` + stop + `]?(?:[ ]?` + regexp.QuoteMeta(strings.TrimSpace(list)) + `[^\n]*)?`
		for _, line := range [...]struct{ key, source string }{
			{ProcsKey, ProcsSourceSessions},
			{"assistant-tasks.admission_procs_one", ProcsSourceSessions},
			{"assistant-tasks.admission_procs_fallback", ProcsSourceFallback},
		} {
			words := strings.TrimRight(i18n.T(lang, line.key), stop)
			pattern := strings.NewReplacer(
				regexp.QuoteMeta("{count}"), `(?:\d+|\{count\})`,
				regexp.QuoteMeta("{limit}"), `(\d+|\{limit\})`,
			).Replace(regexp.QuoteMeta(words))
			out = append(out, procsSentence{lang: lang, source: line.source, probe: longestWords(words), re: regexp.MustCompile(pattern + tail)})
		}
	}
	return out
})

// longestWords is the longest part of a template between its placeholders.
func longestWords(template string) string {
	longest := ""
	for _, part := range strings.FieldsFunc(strings.NewReplacer("{count}", "\x00", "{limit}", "\x00").Replace(template), func(r rune) bool { return r == 0 }) {
		if len(part) > len(longest) {
			longest = part
		}
	}
	return longest
}

// ScopeProcsText returns text with every owner-visible admission_procs sentence in it, whatever language it was stored
// in, replaced by the sentence extensions and scoped callers get (FormatScopedProcsText). The list of occupants goes with
// it, up to the end of its line: a title may contain any punctuation, so nothing after the list begins is kept. Text
// that is itself a JSON value is redacted as one. Text without such a sentence is returned as it is.
func ScopeProcsText(text string) string {
	if trimmed := strings.TrimSpace(text); strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		if raw := []byte(text); mentionsProcs(raw) {
			if scoped, ok := scopeProcsJSON(raw); ok {
				return string(scoped)
			}
		}
	}
	return scopeProcsProse(text)
}

func scopeProcsProse(text string) string {
	for _, sentence := range procsSentences() {
		if !strings.Contains(text, sentence.probe) {
			continue
		}
		text = sentence.re.ReplaceAllStringFunc(text, func(match string) string {
			args := i18n.Args{ProcsArgSource: sentence.source}
			if found := sentence.re.FindStringSubmatch(match); len(found) > 1 && !strings.HasPrefix(found[1], "{") {
				args["limit"] = found[1]
			}
			scoped, _ := FormatScopedProcsText(sentence.lang, args)
			return scoped
		})
	}
	return text
}

// ScopeProcsAnswer returns the encoded answer as extensions and scoped callers may read it: every admission_procs
// sentence in its strings is redacted (ScopeProcsText), and the recorded arguments of such a hit keep only the
// configured limit. The same bytes come back when there is nothing to redact.
func ScopeProcsAnswer(answer []byte) []byte {
	if !mentionsProcs(answer) {
		return answer
	}
	if scoped, ok := scopeProcsJSON(answer); ok {
		return scoped
	}
	return []byte(scopeProcsProse(string(answer)))
}

// ScopeProcsValue is v, something about to be encoded, as ScopeProcsAnswer leaves it: v itself when there is nothing to
// redact.
func ScopeProcsValue(v any) any {
	raw, err := json.Marshal(v)
	if err != nil {
		return v
	}
	if scoped := ScopeProcsAnswer(raw); !bytes.Equal(scoped, raw) {
		return json.RawMessage(scoped)
	}
	return v
}

// mentionsProcs reports whether raw may hold an admission_procs sentence or the arguments of one.
func mentionsProcs(raw []byte) bool {
	for _, word := range [...]string{ProcsKey, `"` + ProcsSourceSessions + `"`, `"` + ProcsSourceFallback + `"`} {
		if bytes.Contains(raw, []byte(word)) {
			return true
		}
	}
	for _, sentence := range procsSentences() {
		if bytes.Contains(raw, []byte(sentence.probe)) {
			return true
		}
	}
	return false
}

// scopeProcsJSON is ScopeProcsAnswer for raw that holds one JSON value; ok is false when it does not.
func scopeProcsJSON(raw []byte) (scoped []byte, ok bool) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if d.Decode(&v) != nil {
		return nil, false
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, false
	}
	v, changed := scopeDecoded(v)
	if !changed {
		return raw, true
	}
	out, err := json.Marshal(v)
	if err != nil {
		return nil, false
	}
	return append(out, raw[len(bytes.TrimRight(raw, "\n")):]...), true
}

func scopeDecoded(v any) (out any, changed bool) {
	switch v := v.(type) {
	case string:
		scoped := ScopeProcsText(v)
		return scoped, scoped != v
	case []any:
		for i := range v {
			next, did := scopeDecoded(v[i])
			v[i], changed = next, changed || did
		}
		return v, changed
	case map[string]any:
		if isProcsArgs(v) {
			return limitOnly(v)
		}
		// A hit recorded before the counting source was: its key alone says what its arguments are.
		if args, ok := v["args"].(map[string]any); ok && v["key"] == ProcsKey {
			v["args"], changed = limitOnly(args)
		}
		for field := range v {
			next, did := scopeDecoded(v[field])
			v[field], changed = next, changed || did
		}
		return v, changed
	}
	return v, false
}

// isProcsArgs reports whether v is the recorded arguments of an admission_procs hit, wherever they are kept.
func isProcsArgs(v map[string]any) bool {
	if v[ProcsArgSource] != ProcsSourceSessions && v[ProcsArgSource] != ProcsSourceFallback {
		return false
	}
	_, counted := v["count"]
	_, limited := v["limit"]
	return counted || limited
}

// limitOnly is args with nothing but the configured limit, and whether that left anything out.
func limitOnly(args map[string]any) (any, bool) {
	out := map[string]any{}
	if limit, ok := args["limit"]; ok {
		out["limit"] = limit
	}
	return out, len(out) != len(args)
}
