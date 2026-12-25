package speaker

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

// Document bodies: a document the user wrote (the source's "authored" signal) is the user's own words, but it can
// carry other people's text (quoted passages, forwarded messages, pasted chat excerpts) or an agent's draft.
// ClassifyBodyLines tells them apart by region on the raw body, before rendering drops blank lines.
const (
	docDatePrefix = `(?:\d{4}[-/.年]\d{1,2}[-/.月]\d{1,2}日?|\d{1,2}[-/月]\d{1,2}日?)\s+`
	docTimeExpr   = `\d{1,2}:\d{2}(?::\d{2})?(?:\s*[APap][Mm])?`
	// docGhostEdgeLines is the number of leading/trailing non-blank lines inspected for document-wide ghostwriting.
	docGhostEdgeLines = 5
)

var (
	// docForwardMark shares forwardMarkerPattern with mail quoteStart (speaker.go): everything after it is excluded.
	docForwardMark = regexp.MustCompile(`(?i)^` + forwardMarkerPattern)
	// docHeading matches a Markdown heading line that closes unmarked reply and chat regions.
	docHeading = regexp.MustCompile(`^#{1,6}\s+\S`)
	// docStamped matches a chat line carrying a time (with optional date) and speaker, or a "Name YYYY-MM-DD HH:MM" /
	// "Name [HH:MM]" chat header line. Everything from this line until the next blank line or heading is excluded.
	docStamped = regexp.MustCompile(
		`^\[?(?:` + docDatePrefix + `)?` + docTimeExpr + `\]?\s+[^:：\n]{1,40}[:：]|` +
			`^\p{L}[\p{L}\p{N}_'-]{0,20}(?:\s+\p{L}[\p{L}\p{N}_'-]{0,20}){0,2}\s+(?:` + docDatePrefix + docTimeExpr + `|\[` + docTimeExpr + `\])\s*[:：]?$`)
	// docLabeled is "Label: text" with a short label made of letters, digits and a few joiners (a speaker prefix).
	docLabeled = regexp.MustCompile(`^(\p{L}[\p{L}\p{N} ._'-]{0,38})[:：]\s*\S`)
	// docYAMLLine is a line a YAML front matter block can hold: an indented line, a comment, a list item or "key: value".
	docYAMLLine = regexp.MustCompile(`^(\s+\S|#|-\s|[^\s:][^:]{0,60}:(\s|$))`)
	// docBlockStart ends a ">" quote's lazy continuation: a heading, list item, fence, rule or table row.
	docBlockStart = regexp.MustCompile("^(#{1,6}\\s|[-*+]\\s|\\d+[.)]\\s|```|~~~|-{3,}$|\\*{3,}$|\\|)")
)

type replyMode int

const (
	replyNone replyMode = iota
	replyAwait
	replyUnmarked
)

// OwnBodyLines says, for each non-blank line of a document body in order (the lines strings.TrimSpace and a split
// on newlines leave, blank ones skipped), whether the author wrote it.
func OwnBodyLines(body string) []bool {
	own, _ := ClassifyBodyLines(body)
	return own
}

// ClassifyBodyLines classifies each non-blank line of a document body in order as the author's own words (own[i]) or
// agent-drafted/ghostwritten text (ghost[i]); lines with both false belong to another person, a code fence, or front
// matter.
//
// Region rules on the raw body:
//   - Forwarded or original message markers (shared with speaker.go quoteStart): excluded through the end of the body.
//   - Reply lead-ins (short lines ending with "wrote:" or "写道："): if the next non-blank line starts with ">" or
//     "＞", only that quote block is excluded; otherwise every line until the next Markdown heading or end of body is
//     excluded (including lists and blank-line-separated paragraphs).
//   - Markdown quote blocks (">" / "＞" and lazy continuations until a blank line or new block).
//   - Timestamped chat lines (optional date + time): excluded through the next blank line or Markdown heading, so
//     multi-line chat messages stay excluded.
//   - Adjacent runs of "Name: text" lines from two or more distinct names (pasted dialogue).
//   - Fenced code blocks (``` or ~~~) and leading YAML front matter.
//
// Document-level ghostwriting on the raw body (never using length, headings, or lists):
//   - A ghostwriting trace (voice.GhostWritten) in the first or last 5 non-blank lines (outside fences/front matter),
//     or assistant handoff/relay framing (voice.DraftFraming / voice.Relayed) in the first 5 non-blank lines, marks
//     the entire document as ghostwritten.
//   - A trace in the middle excludes only its blank-line-delimited paragraph, so discussing AI generation in prose
//     does not discard the rest of the document.
func ClassifyBodyLines(body string) (own, ghost []bool) {
	var (
		texts      []string
		paraIDs    []int
		inCodeOrFM []bool
		inQuote    bool
		inChat     bool
		afterFwd   bool
		replyState replyMode
		fence      string
		prevBlank  = true
		para       = 0
		runStart   = -1
		runNames   = map[string]bool{}
	)
	endRun := func() {
		if runStart >= 0 && len(runNames) >= 2 {
			for i := runStart; i < len(own); i++ {
				own[i] = false
			}
		}
		runStart, runNames = -1, map[string]bool{}
	}
	appendLine := func(t string, isOwn, codeOrFM bool) {
		texts = append(texts, t)
		paraIDs = append(paraIDs, para)
		inCodeOrFM = append(inCodeOrFM, codeOrFM)
		own = append(own, isOwn)
		ghost = append(ghost, false)
	}
	rows := strings.Split(strings.TrimSpace(body), "\n")
	frontMatterEnd := yamlFrontMatterEnd(rows)
	for i, raw := range rows {
		t := strings.TrimSpace(raw)
		if t == "" {
			inQuote, inChat, prevBlank = false, false, true
			endRun()
			para++
			continue
		}
		if i <= frontMatterEnd {
			endRun()
			appendLine(t, false, true)
			prevBlank = false
			continue
		}
		if fence != "" {
			endRun()
			if closesFence(t, fence) {
				fence = ""
				inQuote, prevBlank = false, false
			}
			appendLine(t, false, true)
			continue
		}
		heading := docHeading.MatchString(t)
		if heading {
			inQuote, inChat, replyState = false, false, replyNone
		}
		quote, name, codeOrFM := false, "", false
		switch {
		case afterFwd:
			quote = true
		case docForwardMark.MatchString(t):
			quote, afterFwd = true, true
		case opensFence(t) != "":
			quote, fence, codeOrFM = true, opensFence(t), true
		case replyState == replyUnmarked:
			quote = true
		case replyState == replyAwait:
			replyState = replyNone
			if strings.HasPrefix(t, ">") || strings.HasPrefix(t, "＞") {
				quote, inQuote = true, true
			} else {
				quote, replyState = true, replyUnmarked
			}
		case isReplyLead(t):
			quote, replyState, inQuote, inChat = true, replyAwait, false, false
		case strings.HasPrefix(t, ">") || strings.HasPrefix(t, "＞"):
			quote, inQuote = true, true
		case inQuote && !prevBlank && !docBlockStart.MatchString(t):
			quote = true // lazy continuation of a ">" quote paragraph
		case docStamped.MatchString(t):
			quote, inChat, inQuote = true, true, false
		case inChat:
			quote = true // continuation of a timestamped chat region until blank line or heading
		default:
			inQuote = false
			if m := docLabeled.FindStringSubmatch(t); m != nil {
				name = strings.ToLower(strings.TrimSpace(m[1]))
			}
		}
		if quote || name == "" {
			endRun()
		}
		appendLine(t, !quote, codeOrFM)
		if !quote && name != "" {
			if runStart < 0 {
				runStart = len(own) - 1
			}
			runNames[name] = true
		}
		prevBlank = false
	}
	endRun()

	applyDocGhostwriting(texts, paraIDs, inCodeOrFM, own, ghost)
	return own, ghost
}

func applyDocGhostwriting(texts []string, paraIDs []int, inCodeOrFM, own, ghost []bool) {
	n := len(texts)
	if n == 0 {
		return
	}
	wholeDoc := false
	for k, t := range texts {
		if inCodeOrFM[k] {
			continue
		}
		inOpening := k < docGhostEdgeLines
		inClosing := k >= n-docGhostEdgeLines
		if (inOpening || inClosing) && voice.GhostWritten(t) {
			wholeDoc = true
			break
		}
		if inOpening && (voice.DraftFraming(t) || voice.Relayed(t)) {
			wholeDoc = true
			break
		}
	}
	if wholeDoc {
		for k := range own {
			own[k] = false
			ghost[k] = true
		}
		return
	}
	var ghostParas map[int]bool
	for k, t := range texts {
		if inCodeOrFM[k] {
			continue
		}
		if voice.GhostWritten(t) || voice.DraftFraming(t) || voice.Relayed(t) {
			if ghostParas == nil {
				ghostParas = map[int]bool{}
			}
			ghostParas[paraIDs[k]] = true
		}
	}
	if len(ghostParas) == 0 {
		return
	}
	for k := range own {
		if ghostParas[paraIDs[k]] {
			own[k] = false
			ghost[k] = true
		}
	}
}

// isReplyLead reports whether t is a short quoted-reply lead-in ending with "wrote:" or "写道：".
func isReplyLead(t string) bool {
	n := utf8.RuneCountInString(t)
	if n < 4 || n > 160 {
		return false
	}
	low := strings.ToLower(t)
	return strings.HasSuffix(low, "wrote:") || strings.HasSuffix(t, "写道：") || strings.HasSuffix(t, "写道:")
}

// opensFence returns the fence marker a line opens a fenced code block with (three or more backticks or tildes), or
// "" when the line opens none. A backtick fence's info string holds no backtick.
func opensFence(t string) string {
	for _, c := range []byte{'`', '~'} {
		n := 0
		for n < len(t) && t[n] == c {
			n++
		}
		if n >= 3 && (c != '`' || !strings.Contains(t[n:], "`")) {
			return strings.Repeat(string(c), n)
		}
	}
	return ""
}

// closesFence says whether a line closes the fence opened with marker: the same character, at least as many, and
// nothing else on the line.
func closesFence(t, marker string) bool {
	n := 0
	for n < len(t) && t[n] == marker[0] {
		n++
	}
	return n >= len(marker) && strings.TrimSpace(t[n:]) == ""
}

// yamlFrontMatterEnd is the index in rows of the line that closes a YAML front matter block ("---" ... "---" or
// "...") the body opens with, -1 when it opens with none (a lone "---" is a rule, not a block).
func yamlFrontMatterEnd(rows []string) int {
	if len(rows) == 0 || strings.TrimSpace(rows[0]) != "---" {
		return -1
	}
	for i := 1; i < len(rows); i++ {
		t := strings.TrimSpace(rows[i])
		if t == "---" || t == "..." {
			return i
		}
		if t != "" && !docYAMLLine.MatchString(rows[i]) {
			return -1 // prose between two rules is not a front matter block
		}
	}
	return -1
}
