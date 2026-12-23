package acceptgap

import (
	"regexp"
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

// positionLineSuffix matches an optional :line[-end] or #Lline[-Lend] reference after a file name.
var positionLineSuffix = `(?:(?::\d+(?:-\d+)?)|(?:#L?\d+(?:-L?\d+)?))*$`

// positionFileRef matches a file name carrying a recognized source or document extension,
// optionally followed by line references.
var positionFileRef = regexp.MustCompile(`^[\w.\-@+]+?\.(?:go|ts|tsx|js|jsx|mjs|cjs|py|md|markdown|json|yaml|yml|sql|sh|bash|zsh|rs|java|kt|kts|swift|c|h|cc|cpp|cxx|hpp|hh|rb|php|cs|css|scss|less|html|htm|vue|svelte|toml|xml|proto|graphql|gql|txt|csv|tsv|lock|mod|sum|gradle|properties|env|ini|cfg|conf)` + positionLineSuffix)

// isPositionMetadata reports whether chunk is a genuine position reference (a path containing a
// separator, or a file name with a recognized extension and optional line reference). Ordinary
// sentence-final words ("acceptance.") and dotted semantic identifiers or configuration keys
// ("tasks.require_owner_acceptance") are NOT metadata and keep participating in strict binding.
func isPositionMetadata(chunk string) bool {
	s := strings.Trim(chunk, " \t\r\n.\"'`;:!?")
	if s == "" {
		return false
	}
	if strings.ContainsAny(s, `/\`) {
		return true
	}
	return positionFileRef.MatchString(s)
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
		if !isPositionMetadata(chunk) {
			continue
		}
		for token := range textTokens(chunk) {
			out[token] = struct{}{}
		}
	}
	return out
}

// strictGenericTokens are light action verbs that frame the work but do not identify it; they are
// excluded from strict binding so a criterion "Run production canary validation" binds a Closeout
// line "Production canary validation pending ..." without the fuzzy half-overlap fallback.
var strictGenericTokens = map[string]struct{}{
	"run": {}, "runs": {}, "ran": {}, "verify": {}, "verified": {},
}

// strictTokens is reviewBindingTokens plus the light action verbs that must not count as identity.
func strictTokens(text string) map[string]struct{} {
	tokens := reviewBindingTokens(text)
	for token := range strictGenericTokens {
		delete(tokens, token)
	}
	return tokens
}

// strictRootEquivalent reports whether two Latin tokens are the same work word under a conservative
// common-root rule. Exact tokens match; longer words that share a prefix of at least four letters
// (test/testing, deploy/deployment, verify/verification) match. Unrelated words such as
// production/staging or acceptance/cancellation share no such prefix and stay distinct. CJK and
// short tokens match exactly.
func strictRootEquivalent(a, b string) bool {
	if a == b {
		return true
	}
	if len(a) < 4 || len(b) < 4 {
		return false
	}
	n := min(len(a), len(b))
	prefix := 0
	for prefix < n && a[prefix] == b[prefix] {
		prefix++
	}
	return prefix >= 4
}

func strictTokenMatchesAny(token string, have map[string]struct{}) bool {
	for candidate := range have {
		if strictRootEquivalent(token, candidate) {
			return true
		}
	}
	return false
}

// strictSameWork binds two statements to the same work item without the old half-overlap fallback.
// Every substantive token of the shorter statement must match a token of the longer one (exact or
// conservative same-root), and at least two substantive tokens must agree, so a phrase such as
// "not run" (one substantive token) cannot bridge an unrelated gap. Swapping one distinguishing
// word (production/staging, acceptance/cancellation) therefore fails closed while a shorter
// canonical criterion or title contained in a longer gap still binds.
func strictSameWork(a, b string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	ta, tb := strictTokens(a), strictTokens(b)
	if len(ta) == 0 || len(tb) == 0 {
		return false
	}
	smaller, larger := ta, tb
	if len(larger) < len(smaller) {
		smaller, larger = larger, smaller
	}
	matched := 0
	for token := range smaller {
		if strictTokenMatchesAny(token, larger) {
			matched++
		}
	}
	if matched < 2 {
		return false
	}
	return matched == len(smaller)
}

// strictAnyPart reports whether any single part strictly binds target.
func strictAnyPart(parts []string, target string) bool {
	for _, part := range parts {
		if strictSameWork(target, part) {
			return true
		}
	}
	return false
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
