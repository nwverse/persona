package settings

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
)

// ParseRetentionDays reads a retention value of persona_settings: 0 or "forever", or 1-3650 days.
func ParseRetentionDays(v json.RawMessage) (int, bool) {
	var word string
	if json.Unmarshal(v, &word) == nil && strings.EqualFold(strings.TrimSpace(word), "forever") {
		return 0, true
	}
	var days int
	if strings.TrimSpace(string(v)) == "null" || json.Unmarshal(v, &days) != nil || days < 0 || days > 3650 {
		return 0, false
	}
	return days, true
}

// MinutesDaysLabel spells out the forever sentinel instead of showing a misleading zero-day retention.
func MinutesDaysLabel(l i18n.Lang, days int) string {
	if days == 0 {
		return i18n.T(l, "assistant-settings_tool.minutes_forever")
	}
	return i18n.T(l, "assistant-settings_tool.minutes_days_value", i18n.Args{"days": days})
}
