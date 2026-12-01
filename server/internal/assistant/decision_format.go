package assistant

import (
	"cmp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Decision text formatting and splitting helpers: keep the first-screen headline and Delta-Only option lines
// concise and readable without cutting inside words, versions, numbers, or URLs, while preserving any overflow
// for the collapsible detail panel and full API views.

const (
	decisionHeadlineMaxRunes        = 120
	decisionEvidenceMaxRunes        = 2000
	decisionCardFirstScreenMaxRunes = 200
)

// splitDecisionText splits s into a concise first-screen prefix (at most maxRunes runes) and any remaining
// detail text. Splits prefer paragraph breaks, then sentence boundaries, then clause boundaries (at balanced
// parenthesis depth), then word or CJK boundaries so Latin words, version numbers, and URLs are never cut
// mid-token. When a split occurs mid-sentence (clause/word/hard fallback), rest preserves the full cleaned
// text so expanding the collapsible detail panel never shows an orphaned fragment.
func splitDecisionText(s string, maxRunes int) (head, rest string) {
	cleaned := cleanDecisionText(s)
	if cleaned == "" || maxRunes <= 0 {
		return "", ""
	}
	flat := oneLine(cleaned)
	if utf8.RuneCountInString(flat) <= maxRunes {
		return flat, ""
	}
	// 1. Paragraph break (\n\n): clean lossless split when the opening paragraph already fits.
	if p1, pRest, ok := strings.Cut(cleaned, "\n\n"); ok {
		first := oneLine(p1)
		if n := utf8.RuneCountInString(first); n >= minDecisionParagraphRunes(maxRunes) && n <= maxRunes {
			return first, strings.TrimSpace(pRest)
		}
	}
	// 2. Line break (\n): clean lossless split when the opening line fits.
	if l1, lRest, ok := strings.Cut(cleaned, "\n"); ok {
		first := oneLine(l1)
		if n := utf8.RuneCountInString(first); n >= minDecisionParagraphRunes(maxRunes) && n <= maxRunes {
			return first, strings.TrimSpace(lRest)
		}
	}

	runes := []rune(flat)
	// 3. Hard sentence boundary within maxRunes (no ellipsis needed, lossless remainder).
	minSent := min(8, max(1, maxRunes/4))
	if cut := findSentenceBoundary(runes, minSent, maxRunes); cut > 0 {
		head = strings.TrimSpace(string(runes[:cut]))
		tail := strings.TrimSpace(string(runes[cut:]))
		if strings.Contains(cleaned, "\n") {
			if strings.HasPrefix(cleaned, head) {
				tail = strings.TrimSpace(cleaned[len(head):])
			} else {
				tail = cleaned
			}
		}
		return head, tail
	}

	if maxRunes == 1 {
		return "…", cleaned
	}
	// Reserve one rune for the ellipsis when cutting mid-sentence.
	limit := maxRunes - 1
	minClause := max(minSent, maxRunes/3)

	// 4. Clause boundary within limit, preferring balanced parenthesis depth 0.
	if cut := findClauseBoundary(runes, minClause, limit); cut > 0 {
		prefix := trimTrailingCutPunct(string(runes[:cut]))
		if prefix != "" {
			return prefix + "…", cleaned
		}
	}

	// 5. Word / CJK boundary within limit (never cut inside ASCII words, digits, versions, or URLs).
	if cut := findWordBoundary(runes, minClause, limit); cut > 0 {
		prefix := trimTrailingCutPunct(string(runes[:cut]))
		if prefix != "" {
			return prefix + "…", cleaned
		}
	}
	// Relax minimum length down to 1 so a long leading URL or identifier doesn't force a mid-word cut when
	// an earlier space/boundary exists.
	if cut := findWordBoundary(runes, 1, limit); cut > 0 {
		prefix := trimTrailingCutPunct(string(runes[:cut]))
		if prefix != "" {
			return prefix + "…", cleaned
		}
	}

	// 6. Extreme fallback: single unbroken token longer than maxRunes (e.g. synthetic repeated characters).
	return string(runes[:limit]) + "…", cleaned
}

// clipWordSafe returns a single-line string of at most maxRunes runes without cutting inside words or URLs.
func clipWordSafe(s string, maxRunes int) string {
	head, _ := splitDecisionText(oneLine(s), maxRunes)
	return head
}

func minDecisionParagraphRunes(maxRunes int) int {
	return min(8, max(1, maxRunes/4))
}

func findSentenceBoundary(runes []rune, minCut, maxCut int) int {
	maxCut = min(maxCut, len(runes))
	depth := 0
	bestDepth0, bestAny := -1, -1
	for i := 0; i < maxCut; i++ {
		r := runes[i]
		if isOpenDelim(r) {
			depth++
			continue
		}
		if isCloseDelim(r) {
			if depth > 0 {
				depth--
			}
			continue
		}
		if !isSentenceEndRune(runes, i) {
			continue
		}
		end := i + 1
		for end < maxCut && isTrailingSentenceClose(runes[end]) {
			if isCloseDelim(runes[end]) && depth > 0 {
				depth--
			}
			end++
		}
		if end < minCut || end > maxCut {
			continue
		}
		bestAny = end
		if depth == 0 {
			bestDepth0 = end
		}
	}
	if bestDepth0 > 0 {
		return bestDepth0
	}
	return bestAny
}

func findClauseBoundary(runes []rune, minCut, maxCut int) int {
	maxCut = min(maxCut, len(runes))
	depth := 0
	bestDepth0, bestAny := -1, -1
	for i := 0; i < maxCut; i++ {
		r := runes[i]
		if isOpenDelim(r) {
			depth++
			continue
		}
		if isCloseDelim(r) {
			if depth > 0 {
				depth--
			}
			continue
		}
		if !isClauseEndRune(runes, i) {
			continue
		}
		end := i + 1
		if end < minCut || end > maxCut {
			continue
		}
		bestAny = end
		if depth == 0 {
			bestDepth0 = end
		}
	}
	if bestDepth0 > 0 {
		return bestDepth0
	}
	return bestAny
}

func findWordBoundary(runes []rune, minCut, maxCut int) int {
	maxCut = min(maxCut, len(runes))
	// Prefer a balanced-depth boundary first so we don't leave a dangling unclosed bracket when avoidable.
	depths := make([]int, maxCut+1)
	d := 0
	for i := 0; i < maxCut; i++ {
		if isOpenDelim(runes[i]) {
			d++
		} else if isCloseDelim(runes[i]) && d > 0 {
			d--
		}
		depths[i+1] = d
	}
	bestDepth0, bestAny := -1, -1
	for i := maxCut; i >= minCut; i-- {
		if !isSafeCutPoint(runes, i) {
			continue
		}
		if bestAny < 0 {
			bestAny = i
		}
		if depths[i] == 0 {
			bestDepth0 = i
			break
		}
	}
	if bestDepth0 > 0 {
		return bestDepth0
	}
	return bestAny
}

// isSafeCutPoint reports whether cutting between runes[i-1] and runes[i] avoids splitting an ASCII/Latin
// word, digit run, version number, identifier, or URL token.
func isSafeCutPoint(runes []rune, i int) bool {
	if i <= 0 || i >= len(runes) {
		return true
	}
	prev, next := runes[i-1], runes[i]
	if unicode.IsSpace(prev) || unicode.IsSpace(next) {
		return true
	}
	// Never split inside an active URL token (e.g., https://example.com/a/b).
	if insideURLToken(runes, i) {
		return false
	}
	// Never split inside a Latin/digit/identifier token (e.g. service-alpha, 1.0.0.29, tmp_*, v2/api).
	if isTokenRune(prev) && isTokenRune(next) {
		return false
	}
	// Never leave an opening bracket dangling right at the cut.
	if isOpenDelim(prev) {
		return false
	}
	// Never start the cut right before a closing bracket or CJK punctuation that belongs to prev.
	if isCloseDelim(next) || isAttachedPunct(next) {
		return false
	}
	// Allow breaks between CJK characters or at CJK/non-CJK boundaries.
	return isCJKRune(prev) || isCJKRune(next) || !isTokenRune(prev) || !isTokenRune(next)
}

func isSentenceEndRune(runes []rune, i int) bool {
	r := runes[i]
	switch r {
	case '。', '？', '！': // i18n-ignore: CJK sentence punctuation
		return true
	case '?', '!':
		if insideURLToken(runes, i) {
			return false
		}
		return i+1 == len(runes) || unicode.IsSpace(runes[i+1]) || isTrailingSentenceClose(runes[i+1]) || isCJKRune(runes[i+1])
	case '.':
		if insideURLToken(runes, i) {
			return false
		}
		if i > 0 && unicode.IsDigit(runes[i-1]) && i+1 < len(runes) && unicode.IsDigit(runes[i+1]) {
			return false // decimal or version number (e.g. 1.0.0.29)
		}
		if i+1 < len(runes) && (isTokenRune(runes[i+1]) || runes[i+1] == '.') {
			return false // domain/file/ellipsis (e.g. example.com, foo.go, ...)
		}
		return i+1 == len(runes) || unicode.IsSpace(runes[i+1]) || isTrailingSentenceClose(runes[i+1]) || isCJKRune(runes[i+1])
	default:
		return false
	}
}

func isClauseEndRune(runes []rune, i int) bool {
	r := runes[i]
	switch r {
	case '；', '，', '、', '：': // i18n-ignore: CJK clause punctuation
		return true
	case ';':
		return !insideURLToken(runes, i)
	case ',':
		if insideURLToken(runes, i) {
			return false
		}
		if i > 0 && unicode.IsDigit(runes[i-1]) && i+1 < len(runes) && unicode.IsDigit(runes[i+1]) {
			return false // thousands separator (e.g. 1,516)
		}
		return true
	case ':':
		if insideURLToken(runes, i) {
			return false
		}
		// Only break after ASCII ':' when followed by space or CJK (not 13:17 or https://).
		return i+1 < len(runes) && (unicode.IsSpace(runes[i+1]) || isCJKRune(runes[i+1]))
	case '—', '–', '·':
		return !insideURLToken(runes, i)
	default:
		return false
	}
}

func insideURLToken(runes []rune, i int) bool {
	start := i
	for start > 0 && !unicode.IsSpace(runes[start-1]) && !isCJKRune(runes[start-1]) && !isOpenDelim(runes[start-1]) && !isCloseDelim(runes[start-1]) {
		start--
	}
	end := i
	for end < len(runes) && !unicode.IsSpace(runes[end]) && !isCJKRune(runes[end]) && !isCloseDelim(runes[end]) {
		end++
	}
	if end-start < 8 {
		return false
	}
	tok := string(runes[start:end])
	return strings.Contains(tok, "http://") || strings.Contains(tok, "https://")
}

func isTokenRune(r rune) bool {
	if r < utf8.RuneSelf {
		return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '_' || r == '-' || r == '/' || r == '.' || r == ':' || r == '*' || r == '@' || r == '#' || r == '+' || r == '%'
	}
	return unicode.Is(unicode.Latin, r) || unicode.IsDigit(r)
}

func isCJKRune(r rune) bool {
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r)
}

func isOpenDelim(r rune) bool {
	switch r {
	case '(', '[', '{', '（', '「', '『', '【', '“', '‘': // i18n-ignore: opening brackets/quotes
		return true
	}
	return false
}

func isCloseDelim(r rune) bool {
	switch r {
	case ')', ']', '}', '）', '」', '』', '】', '”', '’': // i18n-ignore: closing brackets/quotes
		return true
	}
	return false
}

func isTrailingSentenceClose(r rune) bool {
	return isCloseDelim(r) || r == '"' || r == '\''
}

func isAttachedPunct(r rune) bool {
	switch r {
	case ',', '.', ';', ':', '?', '!', '，', '。', '；', '：', '？', '！', '、': // i18n-ignore: punctuation
		return true
	}
	return false
}

func trimTrailingCutPunct(s string) string {
	return strings.TrimRightFunc(s, func(r rune) bool {
		if unicode.IsSpace(r) {
			return true
		}
		switch r {
		case ',', ';', ':', '-', '—', '–', '·', '，', '；', '：', '、': // i18n-ignore: trailing clause punctuation
			return true
		}
		return false
	})
}

// appendDecisionDetail joins non-empty, non-duplicate detail sections with blank lines, capped at
// decisionEvidenceMaxRunes.
func appendDecisionDetail(parts ...string) string {
	var kept []string
	for _, p := range parts {
		p = cleanDecisionText(p)
		if p == "" {
			continue
		}
		dup := false
		for _, existing := range kept {
			if existing == p || strings.Contains(existing, p) {
				dup = true
				break
			}
		}
		if !dup {
			kept = append(kept, p)
		}
	}
	if len(kept) == 0 {
		return ""
	}
	joined := strings.Join(kept, "\n\n")
	if utf8.RuneCountInString(joined) <= decisionEvidenceMaxRunes {
		return joined
	}
	return clipMultilineWordSafe(joined, decisionEvidenceMaxRunes)
}

// clipMultilineWordSafe clips multi-paragraph text to at most maxRunes runes while preserving
// existing paragraph breaks (\n\n) and never cutting mid-word.
func clipMultilineWordSafe(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	paras := strings.Split(s, "\n\n")
	var out []string
	used := 0
	for _, p := range paras {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		sep := 0
		if len(out) > 0 {
			sep = 2 // "\n\n"
		}
		rem := maxRunes - used - sep
		if rem <= 0 {
			break
		}
		if n := utf8.RuneCountInString(p); n <= rem {
			out = append(out, p)
			used += sep + n
			continue
		}
		if rem >= 16 || len(out) == 0 {
			if clipped := clipWordSafe(p, rem); clipped != "" {
				out = append(out, clipped)
			}
		}
		break
	}
	return strings.Join(out, "\n\n")
}

// decisionHeadlineAndDetail resolves a decision ask's concise first-screen headline (<= 120 runes) and
// collapsible detail text for both new (Headline + EvidenceDetail) and legacy (Reason-only) records.
func decisionHeadlineAndDetail(a *acceptAsk) (headline, detail string) {
	if a == nil {
		return "", ""
	}
	if strings.TrimSpace(a.Headline) != "" {
		head, overflow := splitDecisionText(a.Headline, decisionHeadlineMaxRunes)
		return head, appendDecisionDetail(overflow, a.EvidenceDetail)
	}
	head, overflow := splitDecisionText(a.Reason, decisionHeadlineMaxRunes)
	return head, appendDecisionDetail(overflow, a.EvidenceDetail)
}

// decisionFullQuestion returns the full question text for API/Web/mobile clients (which already support
// inline expand/collapse), preserving multi-paragraph legacy reasons and combining headline + evidence_detail
// for new split decisions without losing information.
func decisionFullQuestion(a *acceptAsk) string {
	if a == nil {
		return ""
	}
	if strings.TrimSpace(a.Headline) == "" {
		return a.Reason
	}
	// Legacy reason-only asks already keep the complete multi-paragraph rationale in a.Reason.
	if a.Reason != "" && a.Reason != a.Headline {
		return a.Reason
	}
	if strings.TrimSpace(a.EvidenceDetail) == "" {
		return cmp.Or(a.Reason, a.Headline)
	}
	return a.Headline + "\n\n" + a.EvidenceDetail
}
