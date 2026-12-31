package screen

import (
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

var effortSliderTitleRe = lazyre.New(`(?m)^[\t ]*Effort[\t ]*\r?$`)

// EffortSliderTitle reports whether a pane shows a standalone effort header.
func EffortSliderTitle(s string) bool { return effortSliderTitleRe.MatchString(s) }

// EffortPickerShown reports whether the bottom of a plain screen is Claude Code's /effort picker: its "Effort" heading
// above the "←/→ to adjust … Esc to cancel" footer (whatever the confirm keys between, which change with the version
// and the level), with only blank lines or rules under that footer. A footer in the scrollback with the input box
// under it does not count, so a picker that already closed is never closed again.
func EffortPickerShown(s string) bool {
	i := strings.LastIndex(s, "←/→")
	if i < 0 || !EffortSliderTitle(s[:i]) {
		return false
	}
	tail := strings.ToLower(s[i:])
	j := strings.LastIndex(tail, "cancel")
	if j < 0 || !strings.Contains(tail[:j], "adjust") || !strings.Contains(tail[:j], "esc") {
		return false
	}
	for _, l := range strings.Split(tail[j+len("cancel"):], "\n") {
		if t := strings.TrimSpace(l); t != "" && !strings.HasPrefix(t, "─") {
			return false
		}
	}
	return true
}
