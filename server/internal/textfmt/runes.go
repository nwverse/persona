package textfmt

import (
	"strings"
	"unicode/utf8"
)

// ClipRunes keeps at most n runes of s.
func ClipRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// CmpOr returns s when it contains non-whitespace text, otherwise fallback.
func CmpOr(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

// ClipCallbackLabel trims and truncates a card callback label to maxBytes while keeping a
// rune-safe ellipsis. A blank label or non-positive bound yields "".
func ClipCallbackLabel(label string, maxBytes int) string {
	s := OneLine(label)
	if s == "" || maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	const ellipsis = "…"
	budget := maxBytes - len(ellipsis)
	if budget <= 0 {
		return ""
	}
	end := 0
	for i, r := range s {
		next := i + utf8.RuneLen(r)
		if next > budget {
			break
		}
		end = next
	}
	trimmed := strings.TrimSpace(s[:end])
	if trimmed == "" {
		return ""
	}
	return trimmed + ellipsis
}
