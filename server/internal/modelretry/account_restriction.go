package modelretry

import (
	"encoding/json"
	"strings"
)

var (
	accountRestrictionSubjectHints = []string{"account", "organization", "user", "consumer"}
	accountRestrictionActionHints  = []string{"suspend", "disable", "ban", "deactivat", "terminat", "restrict", "block", "lock"}
)

var accountRestrictionTokens = map[string]struct{}{
	"account_suspended":         {},
	"account_disabled":          {},
	"account_banned":            {},
	"account_deactivated":       {},
	"account_terminated":        {},
	"account_blocked":           {},
	"account_locked":            {},
	"account_restricted":        {},
	"organization_suspended":    {},
	"organization_disabled":     {},
	"user_suspended":            {},
	"user_disabled":             {},
	"billing_account_suspended": {},
	"billing_account_disabled":  {},
	"consumer_suspended":        {},
}

var apiErrorEnvelopePrefixes = []string{
	"api error",
	"api 错误", // i18n-ignore: hub notice prefix
	"http ",
	"http/",
	"status",
	"error",
	"upstream",
	"gateway",
	"request ",
	"unexpected status",
	"post ",
	"get ",
	"data:",
}

// AccountRestricted reports whether text carries a structured API error envelope
// whose explicit code/type/status/reason identifies a suspended, disabled, or
// otherwise restricted account. Plain conversation prose, tool output, and
// free-text error messages are ignored so non-envelope mentions never trigger.
func AccountRestricted(text string) bool {
	brace := strings.IndexByte(text, '{')
	if brace < 0 {
		return false
	}
	tail := text[brace:]
	if !containsMarker(tail, accountRestrictionSubjectHints) || !containsMarker(tail, accountRestrictionActionHints) {
		return false
	}
	prefix := strings.TrimSpace(text[:brace])
	if prefix != "" && !hasAPIErrorEnvelopePrefix(prefix) {
		return false
	}
	dec := json.NewDecoder(strings.NewReader(tail))
	var root map[string]any
	if err := dec.Decode(&root); err != nil || root == nil {
		return false
	}
	return envelopeHasAccountRestriction(root, prefix != "")
}

func hasAPIErrorEnvelopePrefix(prefix string) bool {
	if len(prefix) > 200 || strings.ContainsAny(prefix, "\r\n") {
		return false
	}
	p := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(prefix, "⚠️"), "⚠"))
	if p == "" {
		return true
	}
	for _, marker := range apiErrorEnvelopePrefixes {
		if len(p) >= len(marker) && strings.EqualFold(p[:len(marker)], marker) {
			return true
		}
	}
	// Bare HTTP 4xx/5xx status prefix such as "429 {...}" or "503: {...}".
	if len(p) >= 3 && (p[0] == '4' || p[0] == '5') &&
		p[1] >= '0' && p[1] <= '9' && p[2] >= '0' && p[2] <= '9' &&
		(len(p) == 3 || !isASCIIWordByte(p[3])) {
		return true
	}
	return false
}

func envelopeHasAccountRestriction(root map[string]any, hasPrefix bool) bool {
	if errVal, ok := root["error"]; ok && errorValueHasAccountRestriction(errVal, 1) {
		return true
	}
	if resp, ok := root["response"].(map[string]any); ok {
		if errVal, ok := resp["error"]; ok && errorValueHasAccountRestriction(errVal, 1) {
			return true
		}
	}
	if typ, ok := root["type"].(string); ok && strings.EqualFold(strings.TrimSpace(typ), "error") {
		if errorObjectHasAccountRestriction(root, 1) {
			return true
		}
	}
	if hasPrefix {
		return errorObjectHasAccountRestriction(root, 1)
	}
	return false
}

func errorValueHasAccountRestriction(v any, depth int) bool {
	if depth > 4 {
		return false
	}
	switch x := v.(type) {
	case string:
		return isAccountRestrictionToken(x)
	case map[string]any:
		return errorObjectHasAccountRestriction(x, depth)
	default:
		return false
	}
}

func errorObjectHasAccountRestriction(obj map[string]any, depth int) bool {
	if depth > 4 {
		return false
	}
	for _, field := range [...]string{"type", "code", "status", "reason", "error_code", "subcode"} {
		if s, ok := obj[field].(string); ok && isAccountRestrictionToken(s) {
			return true
		}
	}
	if nested, ok := obj["error"]; ok && errorValueHasAccountRestriction(nested, depth+1) {
		return true
	}
	if details, ok := obj["details"].([]any); ok {
		for _, item := range details {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			for _, field := range [...]string{"reason", "code", "type", "status"} {
				if s, ok := m[field].(string); ok && isAccountRestrictionToken(s) {
					return true
				}
			}
		}
	}
	return false
}

func isAccountRestrictionToken(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 48 {
		return false
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z':
			b.WriteByte(c + ('a' - 'A'))
		case c == '-':
			b.WriteByte('_')
		case (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_':
			b.WriteByte(c)
		default:
			return false
		}
	}
	_, ok := accountRestrictionTokens[b.String()]
	return ok
}
