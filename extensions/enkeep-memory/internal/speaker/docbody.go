package speaker

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

const (
	docOpenParen  = `[\[(（【]?`
	docCloseParen = `[\])）】]`
	docDatePart   = `(?:(?:\d{4}[-/.年]\d{1,2}[-/.月]\d{1,2}日?|\d{1,2}[-/月]\d{1,2}日?|昨天|今天)\s*)?`
	docMeridiem   = `(?:(?:上午|下午|晚上|凌晨|中午)\s*)?`
	docTimeCore   = `\d{1,2}:\d{2}(?::\d{2})?(?:\s*[APap][Mm])?`
)

var (
	// docBlockStart ends a ">" quote's lazy continuation: heading, list item, fence, rule, or table row.
	docBlockStart = regexp.MustCompile("^(#{1,6}\\s|[-*+]\\s|\\d+[.)]\\s|```|~~~|-{3,}$|\\*{3,}$|\\|)")
	docHeading    = regexp.MustCompile(`^#{1,6}\s+\S`)
	docListPrefix = regexp.MustCompile(`^(?:[-*+]|\d+[.)])\s+`)
	docUnderBold  = regexp.MustCompile(`__([^_\s][^_]*?)__`)
	// docYAMLKey matches a YAML front matter "key: value" or "key:" line after a leading "---".
	docYAMLKey = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,60}:(?:\s|$)`)
	// docForward matches forwarded/original mail separators (ASCII or fullwidth dashes), "转发自"/"转自",
	// forwarded chat history headers, or mail From headers.
	docForward = regexp.MustCompile(`(?i)^(?:` +
		`[-_=—─－＿＝]{2,}\s*(?:forwarded message|original message|转发的邮件|原始邮件|转发消息)(?:\s*[-_=—─－＿＝]{2,})?|` +
		`(?:begin forwarded message|forwarded from)\b|` +
		`(?:forwarded message|original message|转发的邮件|原始邮件|转发消息)\s*[:：]?$|` +
		`(?:转发自|转自)|` +
		`[\[【](?:合并转发的)?聊天记录[\]】]|` +
		`(?:from|发件人)\s*[:：]\s*\S)`)
	// docChatStart matches a line opening with a clock time (bracketed or unbracketed, with optional date/meridiem).
	docChatStart = regexp.MustCompile(`^(?:[\[(（【]` + docDatePart + docMeridiem + docTimeCore + docCloseParen + `|` +
		docDatePart + docMeridiem + docTimeCore + `(?:\s|[:：]|$))`)
	// docChatHead matches a clock time preceded by no colon and followed by a closing bracket, colon, or end of line.
	// Field lines like "时间：2026-03-10 10:00" and mid-sentence "明天 10:00 开会" do not match.
	docChatHead = regexp.MustCompile(`^[^:：\n]+(?:\s+` + docOpenParen + `|[\[(（【])` + docDatePart + docMeridiem + docTimeCore + `(?:` + docCloseParen + `|\s*[:：]|$)`)
	// docLabeled matches "Name: text" lines for per-section multi-speaker dialogue detection.
	docLabeled = regexp.MustCompile(`^(\p{L}[\p{L}\p{N} ._'-]{0,38})[:：]\s*\S`)
)

// AttributeDocBody decides whether an authored document body appears wholly written by the author.
// Only Markdown quote blocks (">", including lazy continuations until a blank line or new block) and fenced code
// blocks (``` or ~~~) are excluded line by line. Remaining lines are checked (after stripping list prefixes and bold
// markup, and cell by cell for Markdown tables) for whole-document suspect signals ("frontmatter", "forward", "reply",
// "chat", "dialogue", or "ghost"); any hit returns own=nil so the whole document stays at trunk's default handling.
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

	seenLabels := map[string]bool{}
	lastLabel := ""
	for _, t := range kept {
		if strings.HasPrefix(t, "|") && strings.Count(t, "|") >= 2 {
			for _, cell := range strings.Split(t, "|") {
				if s := stripDocMarkup(cell); s != "" {
					if sig := checkDocLineSignals(s); sig != "" {
						return nil, sig
					}
				}
			}
			continue
		}
		heading := docHeading.MatchString(t)
		if heading {
			clear(seenLabels)
			lastLabel = ""
		}
		clean := stripDocMarkup(t)
		if sig := checkDocLineSignals(clean); sig != "" {
			return nil, sig
		}
		if !heading {
			if m := docLabeled.FindStringSubmatch(clean); m != nil {
				name := strings.ToLower(strings.TrimSpace(m[1]))
				if name != lastLabel {
					if seenLabels[name] {
						return nil, "dialogue"
					}
					seenLabels[name] = true
					lastLabel = name
				}
			}
		}
	}
	return own, ""
}

func checkDocLineSignals(s string) string {
	switch {
	case docForward.MatchString(s):
		return "forward"
	case isReplyLine(s):
		return "reply"
	case docChatStart.MatchString(s) || docChatHead.MatchString(s):
		return "chat"
	case voice.GhostWritten(s) || voice.DocHandoff(s):
		return "ghost"
	}
	return ""
}

func stripDocMarkup(s string) string {
	s = strings.ReplaceAll(s, "**", "")
	s = docUnderBold.ReplaceAllString(s, "$1")
	s = strings.TrimSpace(s)
	s = docListPrefix.ReplaceAllString(s, "")
	return strings.TrimSpace(s)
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

func isReplyLine(s string) bool {
	low := strings.ToLower(s)
	if utf8.RuneCountInString(s) >= 4 &&
		(strings.HasSuffix(low, "wrote:") || strings.HasSuffix(low, "wrote：") ||
			strings.HasSuffix(s, "写道：") || strings.HasSuffix(s, "写道:")) {
		return true
	}
	colon := strings.IndexAny(s, ":：")
	if colon <= 0 {
		return false
	}
	head := s[:colon]
	if at := strings.IndexByte(head, '@'); at > 0 && at+1 < len(head) && head[at+1] != ' ' && head[at+1] != '\t' {
		return true
	}
	if utf8.RuneCountInString(head) <= 60 {
		headLow := strings.ToLower(head)
		if strings.HasPrefix(s, "回复") || strings.HasPrefix(s, "引用") || strings.HasPrefix(headLow, "reply to") {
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
