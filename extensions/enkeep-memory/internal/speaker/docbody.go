package speaker

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

const (
	docOpenParen  = `[\[(（]?`
	docCloseParen = `[\])）]?`
	docDatePart   = `(?:(?:\d{4}[-/.年]\d{1,2}[-/.月]\d{1,2}日?|\d{1,2}[-/月]\d{1,2}日?|昨天|今天)\s*)?`
	docMeridiem   = `(?:(?:上午|下午|晚上|凌晨|中午)\s*)?`
	docTimeCore   = `\d{1,2}:\d{2}(?::\d{2})?(?:\s*[APap][Mm])?`
	docTimeStamp  = docOpenParen + docDatePart + docMeridiem + docTimeCore + docCloseParen
)

var (
	// docBlockStart ends a ">" quote's lazy continuation: heading, list item, fence, rule, or table row.
	docBlockStart = regexp.MustCompile("^(#{1,6}\\s|[-*+]\\s|\\d+[.)]\\s|```|~~~|-{3,}$|\\*{3,}$|\\|)")
	// docYAMLKey matches a YAML front matter "key: value" or "key:" line after a leading "---".
	docYAMLKey = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,60}:(?:\s|$)`)
	// docForward matches forwarded/original mail separators (ASCII or fullwidth dashes), "转发自", or mail From headers.
	docForward = regexp.MustCompile(`(?i)^(?:` +
		`[-_=—─－＿＝]{2,}\s*(?:forwarded message|original message|转发的邮件|原始邮件|转发消息)(?:\s*[-_=—─－＿＝]{2,})?|` +
		`(?:begin forwarded message|forwarded from)\b|` +
		`(?:forwarded message|original message|转发的邮件|原始邮件|转发消息)\s*[:：]?$|` +
		`转发自|` +
		`(?:from|发件人)\s*[:：]\s*\S)`)
	// docReplyAt matches pasted @-mention reply lines ("回复 @A：", "引用 @A：", "Reply to @A:", "A @B："),
	// without matching ordinary prose like "@A please confirm".
	docReplyAt = regexp.MustCompile(`(?i)^(?:(?:回复|引用|reply to)\s*|\p{L}[\p{L}\p{N}_'-]{0,20}\s+)@[\p{L}\p{N}_.'-]+(?:\s+[A-Za-z][A-Za-z0-9_.'-]*)?\s*[:：]`)
	// docChatStart matches a line opening with a clock time (optional date, meridiem, relative day, brackets).
	docChatStart = regexp.MustCompile(`^` + docTimeStamp + `(?:\s|[:：]|$)`)
	// docChatEnd matches a line ending with a clock time (optional date, meridiem, relative day, brackets, trailing
	// colon), excluding "Field: 2026-03-10 10:00" lines that already carry a colon before the timestamp.
	docChatEnd = regexp.MustCompile(`^[^:：\n]+(?:\s+` + docOpenParen + `|[\[(（])` + docDatePart + docMeridiem + docTimeCore + docCloseParen + `\s*[:：]?$`)
	// docLabeled matches "Name: text" lines for multi-speaker dialogue detection.
	docLabeled = regexp.MustCompile(`^(\p{L}[\p{L}\p{N} ._'-]{0,38})[:：]\s*\S`)
)

// AttributeDocBody decides whether an authored document body appears wholly written by the author.
// Only Markdown quote blocks (">", including lazy continuations until a blank line or new block) and fenced code
// blocks (``` or ~~~) are excluded line by line. If any remaining line triggers a whole-document suspect signal
// ("frontmatter", "forward", "reply", "chat", "dialogue", or "ghost"), own is nil and suspect names the signal so
// the caller keeps the document at trunk's default unattributed handling.
func AttributeDocBody(body string) (own []bool, suspect string) {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return nil, ""
	}
	rows := strings.Split(trimmed, "\n")
	if isFrontMatterStart(rows) {
		return nil, "frontmatter"
	}

	var (
		kept      []string
		inQuote   bool
		fence     string
		prevBlank = true
	)
	for _, raw := range rows {
		t := strings.TrimSpace(raw)
		if t == "" {
			inQuote, prevBlank = false, true
			continue
		}
		if fence != "" {
			if closesFence(t, fence) {
				fence = ""
				inQuote = false
			}
			own = append(own, false)
			prevBlank = false
			continue
		}
		excluded := false
		switch {
		case opensFence(t) != "":
			excluded, fence, inQuote = true, opensFence(t), false
		case strings.HasPrefix(t, ">") || strings.HasPrefix(t, "＞"):
			excluded, inQuote = true, true
		case inQuote && !prevBlank && !docBlockStart.MatchString(t):
			excluded = true
		default:
			inQuote = false
		}
		own = append(own, !excluded)
		if !excluded {
			kept = append(kept, t)
		}
		prevBlank = false
	}

	labelCounts := map[string]int{}
	for _, t := range kept {
		switch {
		case docForward.MatchString(t):
			return nil, "forward"
		case isReplyLine(t):
			return nil, "reply"
		case docChatStart.MatchString(t) || docChatEnd.MatchString(t):
			return nil, "chat"
		case voice.GhostWritten(t) || voice.DocHandoff(t):
			return nil, "ghost"
		}
		if m := docLabeled.FindStringSubmatch(t); m != nil {
			labelCounts[strings.ToLower(strings.TrimSpace(m[1]))]++
		}
	}
	if hasRepeatedDialogue(labelCounts) {
		return nil, "dialogue"
	}
	return own, ""
}

func isFrontMatterStart(rows []string) bool {
	if len(rows) < 2 || strings.TrimSpace(rows[0]) != "---" {
		return false
	}
	for _, raw := range rows[1:] {
		if t := strings.TrimSpace(raw); t != "" {
			return docYAMLKey.MatchString(t)
		}
	}
	return false
}

func isReplyLine(t string) bool {
	if docReplyAt.MatchString(t) {
		return true
	}
	if utf8.RuneCountInString(t) < 4 {
		return false
	}
	low := strings.ToLower(t)
	return strings.HasSuffix(low, "wrote:") || strings.HasSuffix(t, "写道：") || strings.HasSuffix(t, "写道:")
}

func hasRepeatedDialogue(counts map[string]int) bool {
	if len(counts) < 2 {
		return false
	}
	for _, n := range counts {
		if n >= 2 {
			return true
		}
	}
	return false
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
