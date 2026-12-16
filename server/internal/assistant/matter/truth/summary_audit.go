package truth

import (
	"regexp"
	"strings"
	"sync/atomic"
)

var unsupported atomic.Uint64
var ownerClaim = regexp.MustCompile(`(?i)^(?:#{1,6}\s*|[-*0-9. )]+)?(?:\*\*)?(?:waiting (?:on|for) (?:the )?(?:user|owner)\b|等(?:待)?用户|用户待确认|ユーザー待ち)(?:\*\*)?[\s:：]*(.*)$`) // i18n-ignore: multilingual summary headings
var empty = regexp.MustCompile(`(?i)^(?:none\b|no\b|n/a|unknown|unverified|nothing\b|无|暂无|没有|待核实|不确定|未确认|なし|ありません|未確認|0\b)`)                                                // i18n-ignore: negative or uncertain waits

// ClaimsWait requires a positive entry in the wait section. A bare
// heading, a quotation, or an empty or uncertain section proves nothing.
func ClaimsWait(summary string) bool {
	heading := false
	for _, line := range strings.Split(summary, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if m := ownerClaim.FindStringSubmatch(line); m != nil {
			line = strings.TrimSpace(m[1])
			heading = line == ""
			if heading {
				continue
			}
		} else if !heading || strings.HasPrefix(line, "#") {
			heading = false
			continue
		}
		heading = false
		value := strings.Trim(line, " -*\t：:") // i18n-ignore: punctuation
		if value != "" && !empty.MatchString(value) && !strings.ContainsAny(value, "?？") {
			return true
		} // i18n-ignore: punctuation
	}
	return false
}

func (p Projection) Unsupported(summary string) bool {
	return p.Complete() && len(p.cards) == 0 && ClaimsWait(summary)
}

// AuditSummary counts suspect segment summaries without logging their contents.
func (p Projection) AuditSummary(summary string, logf func(string, ...any)) {
	if logf != nil && p.Unsupported(summary) {
		logf("event=unsupported_owner_wait source=segment_summary mode=shadow count=%d", unsupported.Add(1))
	}
}
