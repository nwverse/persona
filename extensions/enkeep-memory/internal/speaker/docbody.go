package speaker

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

// BodyLineKind classifies one non-blank line of a document body.
type BodyLineKind uint8

const (
	// BodyOther is text that is not the author's prose: front matter, code fences, forwards, quotes, replies, or chat excerpts.
	BodyOther BodyLineKind = iota
	// BodyOwn is the author's own prose.
	BodyOwn
	// BodyGhost is agent-drafted text under the author's name.
	BodyGhost
)

const (
	docDatePrefix     = `(?:\d{4}[-/.年]\d{1,2}[-/.月]\d{1,2}日?|\d{1,2}[-/月]\d{1,2}日?)\s+`
	docTimeExpr       = `\d{1,2}:\d{2}(?::\d{2})?(?:\s*[APap][Mm])?`
	docGhostEdgeLines = 5 // leading/trailing candidate body lines checked for whole-document ghostwriting
)

var (
	docForwardMark = regexp.MustCompile(`(?i)^` + forwardMarkerPattern)
	docHeading     = regexp.MustCompile(`^#{1,6}\s+\S`)
	docStamped     = regexp.MustCompile(
		`^\[?(?:` + docDatePrefix + `)?` + docTimeExpr + `\]?\s+[^:：\n]{1,40}[:：]|` +
			`^\p{L}[\p{L}\p{N}_'-]{0,20}(?:\s+\p{L}[\p{L}\p{N}_'-]{0,20}){0,2}\s+(?:` + docDatePrefix + docTimeExpr + `|\[` + docTimeExpr + `\])\s*[:：]?$`)
	docLabeled    = regexp.MustCompile(`^(\p{L}[\p{L}\p{N} ._'-]{0,38})[:：]\s*\S`)
	docYAMLLine   = regexp.MustCompile(`^(\s+\S|#|-\s|[^\s:][^:]{0,60}:(\s|$))`)
	docBlockStart = regexp.MustCompile("^(#{1,6}\\s|[-*+]\\s|\\d+[.)]\\s|```|~~~|-{3,}$|\\*{3,}$|\\|)")
)

type replyMode uint8

const (
	replyNone replyMode = iota
	replyAwait
	replyUnmarked
)

// ClassifyBodyLines classifies each non-blank line of a document body in order.
// First, region rules exclude non-author text (YAML front matter, code fences, forwarded sections, reply lead-ins and
// unmarked replies, Markdown quotes, timestamped chat excerpts, and multi-speaker dialogues) to produce candidate body
// lines. Ghostwriting is then evaluated solely on those candidate lines, with the opening/closing 5-line windows
// counted in candidate line order so non-author blocks cannot mask or taint the author's prose.
func ClassifyBodyLines(body string) []BodyLineKind {
	var (
		texts      []string
		paraIDs    []int
		kinds      []BodyLineKind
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
			for i := runStart; i < len(kinds); i++ {
				kinds[i] = BodyOther
			}
		}
		runStart, runNames = -1, map[string]bool{}
	}
	appendLine := func(t string, kind BodyLineKind) {
		texts = append(texts, t)
		paraIDs = append(paraIDs, para)
		kinds = append(kinds, kind)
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
			appendLine(t, BodyOther)
			prevBlank = false
			continue
		}
		if fence != "" {
			endRun()
			if closesFence(t, fence) {
				fence = ""
				inQuote, prevBlank = false, false
			}
			appendLine(t, BodyOther)
			continue
		}
		if docHeading.MatchString(t) {
			inQuote, inChat, replyState = false, false, replyNone
		}
		other, name := false, ""
		switch {
		case afterFwd:
			other = true
		case docForwardMark.MatchString(t):
			other, afterFwd = true, true
		case opensFence(t) != "":
			other, fence = true, opensFence(t)
		case replyState == replyUnmarked:
			other = true
		case replyState == replyAwait:
			replyState = replyNone
			if strings.HasPrefix(t, ">") || strings.HasPrefix(t, "＞") {
				other, inQuote = true, true
			} else {
				other, replyState = true, replyUnmarked
			}
		case isReplyLead(t):
			other, replyState, inQuote, inChat = true, replyAwait, false, false
		case strings.HasPrefix(t, ">") || strings.HasPrefix(t, "＞"):
			other, inQuote = true, true
		case inQuote && !prevBlank && !docBlockStart.MatchString(t):
			other = true
		case docStamped.MatchString(t):
			other, inChat, inQuote = true, true, false
		case inChat:
			other = true
		default:
			inQuote = false
			if m := docLabeled.FindStringSubmatch(t); m != nil {
				name = strings.ToLower(strings.TrimSpace(m[1]))
			}
		}
		if other || name == "" {
			endRun()
		}
		if other {
			appendLine(t, BodyOther)
		} else {
			appendLine(t, BodyOwn)
			if name != "" {
				if runStart < 0 {
					runStart = len(kinds) - 1
				}
				runNames[name] = true
			}
		}
		prevBlank = false
	}
	endRun()

	markDocGhostwriting(texts, paraIDs, kinds)
	return kinds
}

func markDocGhostwriting(texts []string, paraIDs []int, kinds []BodyLineKind) {
	var cand []int
	for k, kind := range kinds {
		if kind == BodyOwn {
			cand = append(cand, k)
		}
	}
	if len(cand) == 0 {
		return
	}
	for ci, k := range cand {
		inOpening := ci < docGhostEdgeLines
		inClosing := ci >= len(cand)-docGhostEdgeLines
		if (inOpening || inClosing) && voice.GhostWritten(texts[k]) ||
			inOpening && voice.DocHandoff(texts[k]) {
			for _, ck := range cand {
				kinds[ck] = BodyGhost
			}
			return
		}
	}
	var ghostParas map[int]bool
	for _, k := range cand {
		if voice.GhostWritten(texts[k]) || voice.DocHandoff(texts[k]) {
			if ghostParas == nil {
				ghostParas = map[int]bool{}
			}
			ghostParas[paraIDs[k]] = true
		}
	}
	for _, k := range cand {
		if ghostParas[paraIDs[k]] {
			kinds[k] = BodyGhost
		}
	}
}

func isReplyLead(t string) bool {
	n := utf8.RuneCountInString(t)
	if n < 4 || n > 160 {
		return false
	}
	low := strings.ToLower(t)
	return strings.HasSuffix(low, "wrote:") || strings.HasSuffix(t, "写道：") || strings.HasSuffix(t, "写道:")
}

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

func closesFence(t, marker string) bool {
	n := 0
	for n < len(t) && t[n] == marker[0] {
		n++
	}
	return n >= len(marker) && strings.TrimSpace(t[n:]) == ""
}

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
			return -1
		}
	}
	return -1
}
