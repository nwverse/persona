package prompts

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// styleSampleTag matches any literal opening or closing delimiter tag prefix that
// wraps untrusted style samples, cold-start style profiles, or outbound tone drafts
// (case-insensitive, optional whitespace around '/'), even without a closing '>'.
var styleSampleTag = lazyre.New(`(?i)<(\s*/?\s*(?:owner-style-samples(?:-[a-z0-9_-]*)?|owner-style-profile(?:-[a-z0-9_-]*)?|style_samples(?:_[a-z0-9_-]*)?|style_profile(?:_[a-z0-9_-]*)?|draft_[a-z0-9_-]*)\b)`)

func sanitizeEntityStyleLineField(raw string, escapeAllAngle bool) string {
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); {
		if raw[i] == 0x1b {
			i++
			if i >= len(raw) {
				break
			}
			switch raw[i] {
			case '[':
				i++
				for i < len(raw) && raw[i] >= 0x30 && raw[i] <= 0x3f {
					i++
				}
				for i < len(raw) && raw[i] >= 0x20 && raw[i] <= 0x2f {
					i++
				}
				if i < len(raw) && raw[i] >= 0x40 && raw[i] <= 0x7e {
					i++
				}
			case ']':
				i++
				for i < len(raw) {
					if raw[i] == 0x07 {
						i++
						break
					}
					if raw[i] == 0x1b && i+1 < len(raw) && raw[i+1] == '\\' {
						i += 2
						break
					}
					i++
				}
			default:
				if raw[i] >= 0x40 && raw[i] <= 0x5f {
					i++
				}
			}
			continue
		}
		r, size := utf8.DecodeRuneInString(raw[i:])
		i += size
		if r == utf8.RuneError && size == 1 {
			continue
		}
		if r == '\r' || r == '\n' || r == '\t' || r == 0x2028 || r == 0x2029 {
			b.WriteByte(' ')
			continue
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			continue
		}
		if r != 0x200C && r != 0x200D && ((r >= 0xE0000 && r <= 0xE007F) || unicode.Is(unicode.Cf, r)) {
			continue
		}
		b.WriteRune(r)
	}
	out := strings.Join(strings.Fields(ContextBody(b.String())), " ")
	if escapeAllAngle && strings.ContainsRune(out, '<') {
		out = strings.ReplaceAll(out, "<", "&lt;")
	}
	return out
}

// FormatEntityCommunicationStyle formats a compact, single-line KB entity communication style
// entry for snapshot_entity_memory in the owner's answer language.
func FormatEntityCommunicationStyle(language, name, style string) string {
	n := sanitizeEntityStyleLineField(name, true)
	s := sanitizeEntityStyleLineField(style, false)
	if n == "" || s == "" {
		return ""
	}
	switch {
	case language == "日本語":
		return n + "（コミュニケーションスタイル）：" + s
	case language != "":
		return n + " (communication style): " + s
	default:
		return n + "（沟通风格）：" + s
	}
}

// StyleSampleBody makes a single untrusted owner style sample safe to embed as a
// bullet inside an isolated delimiter block:
//   - escapes any <persona-context> or style/draft delimiter tags (plus any extra
//     caller-supplied forbidden tag names) by rewriting '<' to '&lt;', and
//   - indents continuation lines by two spaces so a sample cannot forge a top-level
//     bullet or unindented closing tag line.
func StyleSampleBody(sample string, forbiddenTags ...string) string {
	out := ContextBody(sample)
	if strings.ContainsRune(out, '<') {
		out = styleSampleTag.ReplaceAllString(out, "&lt;$1")
		for _, tag := range forbiddenTags {
			tag = strings.TrimSpace(tag)
			if tag == "" {
				continue
			}
			// Only allocate a custom regex if the tag wasn't already covered above
			// and actually appears (case-insensitively) in the sample.
			if !strings.Contains(strings.ToLower(out), strings.ToLower(tag)) {
				continue
			}
			re := regexp.MustCompile(`(?i)<(\s*/?\s*` + regexp.QuoteMeta(tag) + `\b)`)
			out = re.ReplaceAllString(out, "&lt;$1")
		}
	}
	if strings.ContainsRune(out, '\n') {
		out = strings.ReplaceAll(out, "\n", "\n  ")
	}
	return out
}
