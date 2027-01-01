package textfmt

import (
	"fmt"
	"strings"
	"time"
)

// ClipRunes keeps at most n runes of s; a budget of 0 or less leaves nothing.
func ClipRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// LastRunes is the end of s, at most n runes, starting with … where it was cut.
func LastRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return "…" + string(r[len(r)-n+1:])
}

// HumanDuration formats d as "25 minutes" / "3 hours" / "2 days" (in Chinese, for prompts and logs).
func HumanDuration(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%d 分钟", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d 小时", int(d.Hours()))
	}
	return fmt.Sprintf("%d 天", int(d.Hours()/24))
}

// CmpOr returns s when it contains non-whitespace text, otherwise fallback.
func CmpOr(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}
