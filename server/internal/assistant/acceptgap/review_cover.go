package acceptgap

import "strings"

// ReviewCovered reports whether the deferred scope and/or carrier text covers every substantive line of an
// independent auto-review's findings, or of its failure text when it produced no findings. A carrier is an open
// linked follow-up or covered-by task; an unrelated carrier never disposes of a blocking or failed review, and
// empty review text fails closed.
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
	for _, target := range targets {
		if strings.TrimSpace(scope) != "" {
			if !CoversWithTitle(scope, carrierID, carrierTitle, parts, target, "") {
				return false
			}
			continue
		}
		covered := false
		for _, part := range parts {
			if Correspond(part, target) {
				covered = true
				break
			}
		}
		if !covered {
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
