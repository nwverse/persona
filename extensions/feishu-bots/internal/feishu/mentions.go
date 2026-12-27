package feishu

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ValidOpenID reports whether id is a valid Feishu Open Platform open_id
// ("ou_" followed by 1..125 ASCII letters, digits, underscores, or hyphens,
// with no leading or trailing whitespace).
func ValidOpenID(id string) bool {
	if !strings.HasPrefix(id, "ou_") || len(id) < 4 || len(id) > 128 || strings.TrimSpace(id) != id {
		return false
	}
	for i := 3; i < len(id); i++ {
		ch := id[i]
		if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' || ch == '-') {
			return false
		}
	}
	return true
}

// ValidChatID reports whether id is a valid Feishu Open Platform chat_id
// ("oc_" followed by 1..125 ASCII letters, digits, underscores, or hyphens,
// with no leading or trailing whitespace).
func ValidChatID(id string) bool {
	if !strings.HasPrefix(id, "oc_") || len(id) < 4 || len(id) > 128 || strings.TrimSpace(id) != id {
		return false
	}
	for i := 3; i < len(id); i++ {
		ch := id[i]
		if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' || ch == '-') {
			return false
		}
	}
	return true
}

type byteSpan struct {
	start int
	end   int
}

type mentionEntry struct {
	name   string
	openID string
}

// RenderCardMentions deterministically rewrites @Name occurrences in Feishu
// Card JSON 2.0 Markdown into native <at id=ou_xxx></at> tags using the
// supplied name -> open_id map.
//
// Safety guarantees:
//   - Only strictly valid Feishu open_ids (ValidOpenID) are emitted; invalid
//     entries and empty names are ignored.
//   - Fenced code blocks (``` / ~~~), inline code spans (`...`), and existing
//     <at ...>...</at> tags are skipped untouched.
//   - Names are matched longest-first and require a safe right boundary so
//     "@刘森甲" is never truncated into "<at id=...>甲" when only "刘森" is
//     known, while trailing punctuation/whitespace ("@张三：", "@张三、",
//     "@张三)", "与 @张三 评估") matches normally.
//   - Left boundary guards against email addresses and ASCII identifiers like
//     "foo@Alice".
//   - Unmatched @Name references are preserved verbatim.
func RenderCardMentions(markdown string, nameToOpenID map[string]string) string {
	if markdown == "" || len(nameToOpenID) == 0 || (!strings.ContainsRune(markdown, '@') && !strings.ContainsRune(markdown, '＠')) {
		return markdown
	}

	candidates := make([]mentionEntry, 0, len(nameToOpenID))
	for rawName, rawID := range nameToOpenID {
		name := strings.TrimSpace(rawName)
		id := strings.TrimSpace(rawID)
		if name == "" || !ValidOpenID(id) {
			continue
		}
		candidates = append(candidates, mentionEntry{name: name, openID: id})
	}
	if len(candidates) == 0 {
		return markdown
	}

	// Longest name first so prefix names never shadow longer names.
	// Tie-break lexicographically for deterministic behavior.
	sort.Slice(candidates, func(i, j int) bool {
		ri := utf8.RuneCountInString(candidates[i].name)
		rj := utf8.RuneCountInString(candidates[j].name)
		if ri != rj {
			return ri > rj
		}
		if len(candidates[i].name) != len(candidates[j].name) {
			return len(candidates[i].name) > len(candidates[j].name)
		}
		return candidates[i].name < candidates[j].name
	})

	protected := collectMentionProtectedSpans(markdown)

	var out strings.Builder
	out.Grow(len(markdown))

	cur := 0
	spanIdx := 0
	for i := 0; i < len(markdown); {
		for spanIdx < len(protected) && protected[spanIdx].end <= i {
			spanIdx++
		}
		if spanIdx < len(protected) && i >= protected[spanIdx].start && i < protected[spanIdx].end {
			i = protected[spanIdx].end
			continue
		}

		r, size := utf8.DecodeRuneInString(markdown[i:])
		if r != '@' && r != '＠' {
			i += size
			continue
		}

		if i > 0 {
			prev, _ := utf8.DecodeLastRuneInString(markdown[:i])
			if isEmailOrWordLeftBoundary(prev) {
				i += size
				continue
			}
		}

		afterAt := i + size
		matched := false
		for _, cand := range candidates {
			if !strings.HasPrefix(markdown[afterAt:], cand.name) {
				continue
			}
			end := afterAt + len(cand.name)
			if spanIdx < len(protected) && end > protected[spanIdx].start {
				continue
			}
			if !isValidMentionRightBoundary(cand.name, markdown[end:]) {
				continue
			}
			out.WriteString(markdown[cur:i])
			out.WriteString("<at id=")
			out.WriteString(cand.openID)
			out.WriteString("></at>")
			cur = end
			i = end
			matched = true
			break
		}
		if !matched {
			i += size
		}
	}

	if cur == 0 {
		return markdown
	}
	out.WriteString(markdown[cur:])
	return out.String()
}

func isEmailOrWordLeftBoundary(prev rune) bool {
	if prev == '_' || prev == '\\' {
		return true
	}
	if prev < utf8.RuneSelf {
		return (prev >= 'a' && prev <= 'z') || (prev >= 'A' && prev <= 'Z') || (prev >= '0' && prev <= '9')
	}
	return false
}

// isValidMentionRightBoundary reports whether the text immediately following a
// matched candidate name terminates the @Name cleanly rather than continuing a
// longer name or identifier.
func isValidMentionRightBoundary(name, rest string) bool {
	if rest == "" {
		return true
	}
	next, _ := utf8.DecodeRuneInString(rest)
	if unicode.IsSpace(next) || unicode.IsPunct(next) || unicode.IsSymbol(next) {
		return true
	}
	// Never split an ASCII word/identifier token (e.g. @AliceSmith, @Bob2, @Bob_1).
	if next < utf8.RuneSelf && (unicode.IsLetter(next) || unicode.IsDigit(next) || next == '_') {
		return false
	}
	// If the candidate ends with a Han/CJK character and the next rune is also
	// a Han character (e.g. "@刘森甲" when only "刘森" is in the map), reject the
	// prefix match so we do not corrupt a longer name.
	last, _ := utf8.DecodeLastRuneInString(name)
	if unicode.Is(unicode.Han, last) && unicode.Is(unicode.Han, next) {
		return false
	}
	// For non-ASCII names followed by ASCII letters/digits, keep the guard above;
	// for ASCII names followed by a CJK verb/particle (e.g. "@Alice负责"), allow.
	if last < utf8.RuneSelf && unicode.Is(unicode.Han, next) {
		return true
	}
	// Reject other letter/digit continuations (e.g. non-Latin scripts continuing a name).
	if unicode.IsLetter(next) || unicode.IsDigit(next) {
		return false
	}
	return true
}

// collectMentionProtectedSpans returns sorted, non-overlapping byte spans for
// fenced code blocks (``` / ~~~), inline code spans (`...`), and existing
// <at ...>...</at> tags.
func collectMentionProtectedSpans(s string) []byteSpan {
	fences := collectFencedCodeSpans(s)
	var spans []byteSpan

	chunkStart := 0
	for _, f := range fences {
		if f.start > chunkStart {
			spans = scanInlineCodeAndAtSpans(s, chunkStart, f.start, spans)
		}
		spans = append(spans, f)
		if f.end > chunkStart {
			chunkStart = f.end
		}
	}
	if chunkStart < len(s) {
		spans = scanInlineCodeAndAtSpans(s, chunkStart, len(s), spans)
	}
	return spans
}

func collectFencedCodeSpans(s string) []byteSpan {
	var spans []byteSpan
	inFence := false
	var fenceChar byte
	var fenceLen int
	fenceStart := 0

	pos := 0
	for pos < len(s) {
		lineStart := pos
		nl := strings.IndexByte(s[pos:], '\n')
		var lineEnd, nextPos int
		if nl < 0 {
			lineEnd = len(s)
			nextPos = len(s)
		} else {
			lineEnd = pos + nl
			nextPos = lineEnd + 1
		}
		line := strings.TrimSuffix(s[lineStart:lineEnd], "\r")

		if !inFence {
			if ch, n, ok := parseFenceOpen(line); ok {
				inFence = true
				fenceChar = ch
				fenceLen = n
				fenceStart = lineStart
			}
		} else if isFenceClose(line, fenceChar, fenceLen) {
			spans = append(spans, byteSpan{start: fenceStart, end: nextPos})
			inFence = false
		}
		pos = nextPos
	}
	if inFence {
		spans = append(spans, byteSpan{start: fenceStart, end: len(s)})
	}
	return spans
}

// stripFenceContainers strips optional leading blockquote markers (`>`) and up
// to 3 leading spaces so fenced code blocks inside blockquotes are also
// protected.
func stripFenceContainers(line string) (string, bool) {
	i := 0
	for {
		spaces := 0
		for i < len(line) && line[i] == ' ' && spaces < 3 {
			i++
			spaces++
		}
		if i < len(line) && line[i] == '>' {
			i++
			if i < len(line) && line[i] == ' ' {
				i++
			}
			continue
		}
		if i < len(line) && line[i] == ' ' {
			// 4+ leading spaces is indented code, not a fence marker.
			return "", false
		}
		return line[i:], true
	}
}

func parseFenceOpen(line string) (byte, int, bool) {
	rest, ok := stripFenceContainers(line)
	if !ok || len(rest) < 3 {
		return 0, 0, false
	}
	ch := rest[0]
	if ch != '`' && ch != '~' {
		return 0, 0, false
	}
	n := 0
	for n < len(rest) && rest[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, false
	}
	// CommonMark: backtick info strings cannot contain backticks.
	if ch == '`' && strings.IndexByte(rest[n:], '`') >= 0 {
		return 0, 0, false
	}
	return ch, n, true
}

func isFenceClose(line string, ch byte, minLen int) bool {
	rest, ok := stripFenceContainers(line)
	if !ok || len(rest) < minLen {
		return false
	}
	n := 0
	for n < len(rest) && rest[n] == ch {
		n++
	}
	if n < minLen {
		return false
	}
	for n < len(rest) && (rest[n] == ' ' || rest[n] == '\t') {
		n++
	}
	return n == len(rest)
}

func scanInlineCodeAndAtSpans(s string, chunkStart, chunkEnd int, dst []byteSpan) []byteSpan {
	chunk := s[chunkStart:chunkEnd]
	for i := 0; i < len(chunk); {
		if chunk[i] == '\\' && i+1 < len(chunk) {
			i += 2
			continue
		}
		if chunk[i] == '`' {
			ticks := 1
			for i+ticks < len(chunk) && chunk[i+ticks] == '`' {
				ticks++
			}
			k := i + ticks
			found := -1
			for k < len(chunk) {
				if chunk[k] == '\n' && k+1 < len(chunk) && chunk[k+1] == '\n' {
					break
				}
				if chunk[k] == '`' {
					runLen := 1
					for k+runLen < len(chunk) && chunk[k+runLen] == '`' {
						runLen++
					}
					if runLen == ticks {
						found = k + runLen
						break
					}
					k += runLen
					continue
				}
				k++
			}
			if found > 0 {
				dst = append(dst, byteSpan{start: chunkStart + i, end: chunkStart + found})
				i = found
				continue
			}
			i += ticks
			continue
		}
		if chunk[i] == '<' {
			if end, ok := matchExistingAtTagEnd(chunk, i); ok {
				dst = append(dst, byteSpan{start: chunkStart + i, end: chunkStart + end})
				i = end
				continue
			}
		}
		i++
	}
	return dst
}

// matchExistingAtTagEnd matches an existing Feishu <at ...>...</at> tag (case-insensitive)
// starting at pos and returns its exclusive end index.
func matchExistingAtTagEnd(s string, pos int) (int, bool) {
	if pos+4 >= len(s) || s[pos] != '<' {
		return 0, false
	}
	if (s[pos+1] != 'a' && s[pos+1] != 'A') || (s[pos+2] != 't' && s[pos+2] != 'T') {
		return 0, false
	}
	if s[pos+3] != ' ' && s[pos+3] != '\t' && s[pos+3] != '>' {
		return 0, false
	}
	gt := strings.IndexByte(s[pos+3:], '>')
	if gt < 0 {
		return 0, false
	}
	openEnd := pos + 3 + gt
	if strings.ContainsAny(s[pos+3:openEnd], "\r\n<") {
		return 0, false
	}
	for j := openEnd + 1; j+5 <= len(s); j++ {
		if s[j] == '\n' || s[j] == '\r' {
			return 0, false
		}
		if s[j] == '<' && s[j+1] == '/' &&
			(s[j+2] == 'a' || s[j+2] == 'A') &&
			(s[j+3] == 't' || s[j+3] == 'T') &&
			s[j+4] == '>' {
			return j + 5, true
		}
		if s[j] == '<' {
			return 0, false
		}
	}
	return 0, false
}
