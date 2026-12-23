package acceptgap

import (
	"regexp"
	"strings"
	"unicode"
)

// ReviewCovered reports whether the carrier task's own text (title, notes, done_when criteria) covers every
// substantive line of an independent auto-review's findings, or of its failure text when it produced no findings.
// When a deferred scope is named, it must bind to the same findings too: a scope alone never disposes of a blocking
// or failed review, and neither does an unrelated carrier. Every distinctive token of each finding must appear in the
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
		// Direction is fixed: the finding/requirement tokens must all be carried by the candidate text.
		// A shorter generic candidate (e.g. "Run smoke tests") can never cover a more specific requirement
		// ("Run production smoke tests"), and a candidate may add context words freely.
		if !anyPartCovers(parts, target) {
			return false
		}
		if hasScope && !anyPartCovers(scopeParts, target) {
			return false
		}
	}
	return true
}

// anyPartCovers reports whether any single candidate part covers the requirement statement.
func anyPartCovers(parts []string, requirement string) bool {
	for _, part := range parts {
		if CoversRequirement(requirement, part) {
			return true
		}
	}
	return false
}

// CoversRequirement reports whether every substantive token of requirement has a conservative match in
// candidate. The relation is strictly one-way: candidate may contain extra words but must not drop or swap any
// requirement token. A requirement with no substantive token fails closed.
func CoversRequirement(requirement, candidate string) bool {
	req := bindingTokens(requirement)
	if len(req) == 0 {
		return false
	}
	have := bindingTokens(candidate)
	for token := range req {
		if !tokenSetMatches(token, have) {
			return false
		}
	}
	return true
}

// bindingTokens returns the substantive identity tokens of one statement. Position and level metadata is removed
// only at the position where it occurs: a spelling such as "acceptance" inside a path chunk
// ("server/acceptance.go:123") is dropped for that chunk alone, while the same word in a body chunk
// ("Add integration tests for task acceptance.") is retained. Pure function words are filtered; action verbs that
// distinguish work (add, fix, delete, migrate, verify) stay.
func bindingTokens(text string) map[string]struct{} {
	tokens := map[string]struct{}{}
	for _, chunk := range metadataChunks(text) {
		if isMetadataChunk(chunk) {
			continue
		}
		for token := range strictWordTokens(chunk) {
			tokens[token] = struct{}{}
		}
	}
	return tokens
}

// metadataChunks splits text into the same whitespace/punctuation chunks used for position classification, keeping
// punctuation attached so "review_cover.go:47-55" stays one chunk while sentence punctuation stays on body words.
func metadataChunks(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune(",;()[]{}\"'`", r)
	})
}

// isMetadataChunk reports whether one chunk is position/level metadata: a severity marker, a bare number or line
// range, or a genuine file path/name reference. Ordinary words and dotted semantic identifiers stay substantive.
func isMetadataChunk(chunk string) bool {
	s := strings.Trim(chunk, " \t\r\n.\"'`;:!?")
	if s == "" {
		return false
	}
	if isSeverityToken(strings.ToLower(s)) {
		return true
	}
	if isLineRangeChunk(s) {
		return true
	}
	if isNumberToken(s) {
		return true
	}
	return isPositionMetadata(chunk)
}

// lineRangeChunk matches an optional L prefix followed by digits and an optional -end range, e.g. L10-L20 or 12-18.
var lineRangeChunk = regexp.MustCompile(`^[Ll]?\d+(?:[-–]\d+)?$`)

func isLineRangeChunk(s string) bool {
	return lineRangeChunk.MatchString(s)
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

// strictStopwords are pure function words that never identify work. Light framing verbs that merely introduce an
// action ("run", "complete") are non-identity too; content verbs such as add/fix/delete/migrate remain required.
var strictStopwords = map[string]struct{}{
	"a": {}, "an": {}, "the": {}, "to": {}, "for": {}, "of": {}, "in": {}, "on": {}, "at": {},
	"by": {}, "with": {}, "and": {}, "or": {}, "is": {}, "are": {}, "was": {}, "were": {}, "been": {},
	"be": {}, "this": {}, "that": {},
	"as": {}, "it": {}, "its": {}, "from": {}, "into": {}, "than": {}, "then": {}, "but": {}, "if": {},
	"when": {}, "while": {}, "via": {}, "per": {}, "up": {}, "out": {}, "off": {}, "about": {}, "after": {},
	"before": {}, "between": {}, "through": {}, "over": {}, "under": {}, "again": {}, "very": {},
	"not": {}, "no": {},
	// Light action framing that does not distinguish one work item from another.
	"run": {}, "runs": {}, "ran": {}, "complete": {}, "completes": {}, "completed": {}, "finish": {},
	"finishes": {}, "finished": {}, "do": {}, "does": {}, "done": {}, "make": {}, "makes": {}, "made": {},
}

// strictWordTokens extracts identity tokens from one already-classified body chunk. Latin words keep at least two
// runes (so short content words such as "ui" survive while "a"/"to" do not), numbers are dropped as metadata, and
// CJK text keeps its unigram/bigram segmentation.
func strictWordTokens(text string) map[string]struct{} {
	tokens := map[string]struct{}{}
	var latin strings.Builder
	flushLatin := func() {
		word := strings.ToLower(latin.String())
		latin.Reset()
		if word == "" || isNumberToken(word) {
			return
		}
		if _, stop := strictStopwords[word]; stop {
			return
		}
		if len([]rune(word)) < 2 {
			return
		}
		tokens[word] = struct{}{}
	}
	var cjk []rune
	flushCJK := func() {
		if len(cjk) == 1 {
			tokens[string(cjk)] = struct{}{}
		}
		for i := 0; i+1 < len(cjk); i++ {
			tokens[string(cjk[i:i+2])] = struct{}{}
		}
		cjk = nil
	}
	for _, r := range text {
		switch {
		case r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9':
			flushCJK()
			latin.WriteRune(r)
		case unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r):
			flushLatin()
			cjk = append(cjk, r)
		default:
			flushLatin()
			flushCJK()
		}
	}
	flushLatin()
	flushCJK()
	return tokens
}

// explicitRootEquivalence is the small closed set of morphological root mappings that suffix rules cannot derive
// (verify/verification). Everything else matches only exactly or through the conservative inflection rules.
var explicitRootEquivalence = map[string]string{
	"verify":       "verification",
	"verifies":     "verification",
	"verified":     "verification",
	"verifying":    "verification",
	"verification": "verify",
}

// tokenSetMatches reports whether token has an exact or conservatively inflected match in have.
func tokenSetMatches(token string, have map[string]struct{}) bool {
	for candidate := range have {
		if tokenEquivalent(token, candidate) {
			return true
		}
	}
	return false
}

// tokenEquivalent reports whether two Latin identity tokens name the same word under exact equality, the tiny
// explicit root map, or conservative inflection (regular plural and tense suffixes with an exactly equal stem).
// Arbitrary prefix sharing is deliberately absent: production must not match product, staging must not match
// production, and acceptance must not match cancellation.
func tokenEquivalent(a, b string) bool {
	if a == b {
		return true
	}
	if root, ok := explicitRootEquivalence[a]; ok && root == b {
		return true
	}
	if root, ok := explicitRootEquivalence[b]; ok && root == a {
		return true
	}
	return inflectedForm(a, b) || inflectedForm(b, a)
}

// inflectedForm reports whether long is a regular inflection of short with an exactly equal stem.
func inflectedForm(short, long string) bool {
	if len(short) < 3 || len(long) <= len(short) {
		return false
	}
	// Plural / third-person singular: categories -> category, boxes -> box, tests -> test.
	if strings.HasSuffix(long, "ies") && len(long) > 4 {
		if long[:len(long)-3]+"y" == short { // categories -> category
			return true
		}
	}
	if strings.HasSuffix(long, "es") && len(long) > 3 {
		if long[:len(long)-2] == short { // boxes -> box, classes -> class
			return true
		}
	}
	if strings.HasSuffix(long, "s") && !strings.HasSuffix(long, "ss") && len(long) > 3 {
		if long[:len(long)-1] == short {
			return true
		}
	}
	// Past tense: deployed -> deploy, completed -> complete, tested -> test.
	if strings.HasSuffix(long, "ed") && len(long) > 4 {
		if long[:len(long)-2] == short {
			return true
		}
		if long[:len(long)-1] == short { // e-drop: completed -> complete
			return true
		}
	}
	// Progressive: testing -> test, running -> run (doubled final consonant).
	if strings.HasSuffix(long, "ing") && len(long) > 5 {
		stem := long[:len(long)-3]
		if stem == short {
			return true
		}
		if len(stem) >= 2 && stem[len(stem)-1] == stem[len(stem)-2] && stem[:len(stem)-1] == short {
			return true
		}
	}
	return false
}

// strictAnyPart reports whether any single part covers target as a requirement. It is the directional predicate
// used by disposition checks: the target gap/finding must be fully carried by the candidate part.
func strictAnyPart(parts []string, target string) bool {
	return anyPartCovers(parts, target)
}

// strictSameWork reports whether two statements name the same work item via directional coverage in either
// orientation. It is reserved for correspondence between two descriptive statements (scope vs carrier part);
// disposition-vs-gap checks use CoversRequirement in the fixed requirement->candidate direction.
func strictSameWork(a, b string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	return CoversRequirement(a, b) || CoversRequirement(b, a)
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
