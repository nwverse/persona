package dispatchcap

import "github.com/nwverse/persona/server/internal/i18n"

// Receipt notice keys for launch options the selected launcher cannot take. The root owns the i18n language of the
// call; this package owns the key names and argument shape.
const (
	NoticeStartModeDroppedKey   = "assistant-execution.notice_start_mode_dropped"
	NoticeStartEffortDroppedKey = "assistant-execution.notice_start_effort_dropped"
)

// StartOptionDroppedWarning renders the receipt line for a permission mode or effort the selected launcher cannot take.
func StartOptionDroppedWarning(lang i18n.Lang, key, launcher, value string) string {
	return i18n.T(lang, key, i18n.Args{"runtime": launcher, "value": value})
}

// StartEffortDropWarning renders the effort-dropped receipt line, preferring the effort resolution dropped and
// remembered in resolvedDropped when the task no longer carries one. It returns "" when nothing was dropped.
func StartEffortDropWarning(lang i18n.Lang, launcher, current, resolvedDropped string) string {
	value := current
	if value == "" {
		value = resolvedDropped
	}
	if value == "" {
		return ""
	}
	return StartOptionDroppedWarning(lang, NoticeStartEffortDroppedKey, launcher, value)
}
