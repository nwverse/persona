package kb

import (
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

var (
	statusCheck    = lazyre.New(`(?i)\b(?:health[ -]?check|post[ -]?deploy|monitoring|status report)\b|巡检|巡檢|監視結果`) // i18n-ignore: archive vocabulary
	statusRevision = lazyre.New(`(?i)\b[0-9a-f]{7,40}\b`)
	statusCounter  = lazyre.New(`\b[A-Za-z_][A-Za-z0-9_]*\s*=\s*[0-9]+\b`)
)

// AutomatedStatus recognizes the same machine report in a message or a
// paraphrased fact. A status word or a pasted revision alone is insufficient.
func AutomatedStatus(text string) bool {
	return statusCheck.MatchString(text) && statusRevision.MatchString(text) && statusCounter.MatchString(text)
}

// AutomatedDay checks one message at a time. A day is a digest-verified archive
// unit: editing individual rows would invalidate its digest on dispatch.
func AutomatedDay(chat *Chat, text string) bool {
	if chat.Kind != RuleDM || !strings.Contains(text, "=") {
		return false
	}
	_, _, messages := dayLines(text)
	for _, msg := range messages {
		if AutomatedStatus(msg.text) {
			return true
		}
	}
	return false
}
