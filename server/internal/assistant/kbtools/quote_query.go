package kbtools

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
)

// recallQueryBytes bounds what automatic recall searches for. Reranking cost
// grows with query length times candidates, so a pasted page or a status report
// would spend the whole foreground budget and still rank poorly. Worker handoff
// uses the same bound.
const recallQueryBytes = 256

// stripQuotedReply removes Markdown blockquote lines (including the
// "> Comment ..." reply headers) from a retrieval query. Only the text the
// user newly wrote is searched. If the whole message is a quote, callers fall
// back to the original query because the quote is then all there is.
//
// Credential and privacy screening must run on the original text before this
// function; stripping is retrieval-only and must not hide quoted credentials.
func stripQuotedReply(query string) string {
	var kept []string
	for _, line := range strings.Split(query, "\n") {
		if strings.HasPrefix(strings.TrimLeft(line, " \t"), ">") {
			continue
		}
		kept = append(kept, line)
	}
	stripped := strings.TrimSpace(strings.Join(kept, "\n"))
	if stripped == "" {
		return strings.TrimSpace(query)
	}
	return stripped
}

// focusRecallQuery picks what a long message asks: its questions, latest first,
// or its opening and closing clauses when it has none. Other clauses are left
// out even if they would fit, because unrelated terms dilute relevance ranking.
// Callers must screen the complete message first. This only selects text.
func focusRecallQuery(query string) string {
	if len(query) <= recallQueryBytes {
		return query
	}
	var clauses []string
	for _, clause := range splitClauses(query) {
		if memoryapp.HasFactSubject(clause) && !slices.Contains(clauses, clause) {
			clauses = append(clauses, clause)
		}
	}
	if len(clauses) == 0 {
		return clipQuery(query, recallQueryBytes)
	}
	var order []int
	for i, clause := range slices.Backward(clauses) {
		if strings.HasSuffix(clause, "?") || strings.HasSuffix(clause, "？") { // i18n-ignore: question mark
			order = append(order, i)
		}
	}
	if len(order) == 0 {
		order = []int{0, len(clauses) - 1}
	}
	var kept []int
	used := 0
	for _, i := range order {
		if slices.Contains(kept, i) {
			continue
		}
		if len(kept) == 0 {
			clauses[i] = clipQuery(clauses[i], recallQueryBytes)
		} else if used+1+len(clauses[i]) > recallQueryBytes {
			continue
		}
		used += len(clauses[i]) + min(len(kept), 1)
		kept = append(kept, i)
	}
	slices.Sort(kept)
	out := make([]string, len(kept))
	for i, k := range kept {
		out[i] = clauses[k]
	}
	return strings.Join(out, "\n")
}

// splitClauses ends a clause at a line break or sentence punctuation. An ASCII
// stop counts only before a space, so versions, paths and decimals stay whole.
func splitClauses(text string) []string {
	var out []string
	start := 0
	flush := func(end int) {
		if clause := strings.TrimSpace(strings.TrimLeft(text[start:end], "-*#+• \t\r\n")); clause != "" {
			out = append(out, clause)
		}
		start = end
	}
	for i, r := range text {
		end := i + utf8.RuneLen(r)
		switch r {
		case '\n', '。', '！', '？', '；': // i18n-ignore: sentence punctuation
			flush(end)
		case '.', '!', '?', ';':
			if end == len(text) || text[end] == ' ' || text[end] == '\n' {
				flush(end)
			}
		}
	}
	flush(len(text))
	return out
}

// clipQuery cuts at a character boundary and drops a split ASCII word, which
// could otherwise read as a different identifier.
func clipQuery(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	end := limit
	for !utf8.RuneStart(text[end]) {
		end--
	}
	word := func(r rune) bool {
		return r <= unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("_-./:", r))
	}
	if next, _ := utf8.DecodeRuneInString(text[end:]); word(next) {
		if cut := strings.TrimRightFunc(text[:end], word); cut != "" {
			end = len(cut)
		}
	}
	return strings.TrimSpace(text[:end])
}
