package acceptgap

import (
	"strings"
	"unicode"
)

// ReviewCovered reports whether the carrier task's own text (title, notes, done_when criteria) covers every
// substantive line of an independent auto-review's findings, or of its failure text when it produced no findings.
// When a deferred scope is named, it must bind to the same findings too: a scope alone never disposes of a blocking
// or failed review, and neither does an unrelated carrier. Each finding's distinctive tokens must appear in the
// carrier and scope, so two different work items that merely share half their words never cover each other.
// An empty carrier id or empty review text fails closed.
func ReviewCovered(scope, carrierID, carrierTitle, carrierNotes string, criteria []string, findings, failureText string) bool {
	if strings.TrimSpace(carrierID) == "" {
		return false
	}
	targets := reviewStatements(findings)
	if len(targets) == 0 {
		targets = reviewStatements(failureText)
	}
	if len(targets) == 0 {
		return false
	}
	parts := FollowUpParts(carrierTitle, carrierNotes, criteria...)
	hasScope := strings.TrimSpace(scope) != ""
	scopeParts := ScopeParts(scope)
	for _, target := range targets {
		required := reviewBindingTokens(target)
		if len(required) == 0 {
			return false
		}
		if !reviewPartsBind(parts, required) {
			return false
		}
		if hasScope && !reviewPartsBind(scopeParts, required) {
			return false
		}
	}
	return true
}

// reviewBindingTokens returns the distinctive tokens of one finding that a carrier part or scope must contain to
// bind to that exact item. Severity markers, file paths/names and bare numbers are review metadata, not work
// identity, so they stay optional while distinguishing work words such as "acceptance" or "cancellation" remain
// required.
func reviewBindingTokens(text string) map[string]struct{} {
	tokens := textTokens(text)
	if len(tokens) == 0 {
		return nil
	}
	for token := range reviewMetadataTokens(text) {
		delete(tokens, token)
	}
	return tokens
}

func reviewPartsBind(parts []string, required map[string]struct{}) bool {
	for _, part := range parts {
		have := textTokens(part)
		ok := true
		for token := range required {
			if _, found := have[token]; !found {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

func reviewMetadataTokens(text string) map[string]struct{} {
	out := map[string]struct{}{}
	for token := range textTokens(text) {
		if isSeverityToken(token) || isNumberToken(token) {
			out[token] = struct{}{}
		}
	}
	for _, chunk := range strings.FieldsFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune(",;()[]{}\"'`", r)
	}) {
		if !strings.ContainsAny(chunk, "./\\") {
			continue
		}
		for token := range textTokens(chunk) {
			out[token] = struct{}{}
		}
	}
	return out
}

func isSeverityToken(token string) bool {
	return len(token) == 2 && token[0] == 'p' && token[1] >= '0' && token[1] <= '3'
}

func isNumberToken(token string) bool {
	if token == "" {
		return false
	}
	for _, r := range token {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func reviewStatements(text string) []string {
	var out []string
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "-*#0123456789.)、 ")) // i18n-ignore: list markers matched in prose
		if line != "" && NormalizedWords(line) != "" {
			out = append(out, line)
		}
	}
	return out
}
