package acceptgap

import "strings"

// ReviewCovered reports whether the carrier task's own text (title, notes, done_when criteria) covers every
// substantive line of an independent auto-review's findings, or of its failure text when it produced no findings.
// When a deferred scope is named, it must cover the same findings too: a scope alone never disposes of a blocking
// or failed review, and neither does an unrelated carrier. An empty carrier id or empty review text fails closed.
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
	for _, target := range targets {
		if !correspondsAny(parts, target) {
			return false
		}
		if hasScope && !CoversWithTitle(scope, carrierID, "", nil, target, "") {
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
