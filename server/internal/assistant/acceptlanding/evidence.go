package acceptlanding

import (
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// EvidenceHasGap reports whether check evidence explicitly names unfinished
// verification. Ordinary negative research findings and quoted historical
// prose are not completion signals. Moved out of the assistant root package so
// the root package keeps shrinking (archguard assistant-root).
var EvidenceHasGap = evidenceHasGap

// AcceptanceGapEvidence matches explicit unfinished-verification wording.
var acceptanceGapEvidence = lazyre.New(`(?i)(?:^|[;；\n.,，。!?！？][[:space:]]*)(?:missing[[:space:]:：]|not (?:yet )?(?:run|tested|verified)(?:[[:space:].:;]|$)|untested(?:[[:space:].:;]|$)|(?:(?:ci|build|checks?)[[:space:]:：]+(?:(?:is|are|was|were)[[:space:]]+)?(?:still[[:space:]]+)?)?pending(?:[[:space:].,;:!?]|$)|not yet(?:[[:space:].,;:!?]|$)|still missing[[:space:]]|未验证|未测试|未执行|尚未验证|还缺|缺少)|(?:verification|validation|acceptance|tests?)[[:space:]]+(?:is |are |was |were )?(?:still )?(?:missing|pending|not (?:yet )?(?:run|verified|complete))(?:[[:space:].:;]|$)|待(?:验证|测试|验收|执行)|未(?:完成|验证|测试|执行)|仍缺(?:少)?|尚缺`) // i18n-ignore: evidence supplied by agents

// Any explicit "<noun> pending" / "<noun> is still pending" report is an
// unfinished signal, beyond the ci/checks/verification nouns above. It is
// evaluated separately so a directly negated tail ("it is not pending") can be
// excluded; RE2 has no negative lookahead to put that in one expression.
var genericPendingEvidence = lazyre.New(`(?i)[a-z][a-z-]*(?:[[:space:]]+[a-z][a-z-]*){0,2}[[:space:]]+(?:(?:is|are|was|were|been)[[:space:]]+)?(?:still[[:space:]]+)?pending[[:space:]]*$`)
var negatedPendingTail = lazyre.New(`(?i)\bnot\b(?:[[:space:]]+(?:is|are|was|were|been|still|yet|actually|currently|now))*[[:space:]]+pending[[:space:]]*$`)

// A pending-item description can report completion rather than an unfinished status.
// Match the complete statement, so later unfinished work cannot be exempted with it.
// The be verb is optional: "Pending checks complete" is as completed as "are complete".
var completedPendingEvidence = lazyre.New(`(?i)^pending[[:space:]]+(?:checks?|tests?|work|items?|verification|validation|acceptance)[[:space:]]+(?:(?:are|is|were|was)[[:space:]]+)?\b(?:complete|completed|done|finished|resolved)$`)

// A conjunction can join a negated clause to a later, un-negated gap claim with
// no punctuation. Split it first so the negation exempts only its own clause and
// the joined clause is still evaluated (ARK reviews #21629). "yet" is not split:
// it would break the "not yet" gap phrase; a comma before "yet" already splits.
var contrastClauseBoundary = lazyre.New(`(?i)[[:space:]]+(?:but|however|and|while)\b[,:]?[[:space:]]+`)

func evidenceHasGap(text string) bool {
	text = contrastClauseBoundary.ReplaceAllString(text, "; ")
	// i18n-ignore: CJK punctuation are statement separators, not user copy.
	for _, statement := range strings.FieldsFunc(text, func(r rune) bool {
		return strings.ContainsRune(";；\n.,，。!?！？", r) // i18n-ignore: statement separators
	}) {
		statement = strings.TrimSpace(statement)
		lower := strings.ToLower(statement)
		if strings.HasPrefix(lower, "no ") || strings.HasPrefix(lower, "nothing ") || strings.HasPrefix(lower, "there is no ") || strings.HasPrefix(lower, "there are no ") {
			continue
		}
		if completedPendingEvidence.MatchString(statement) {
			continue
		}
		if acceptanceGapEvidence.MatchString(statement) {
			return true
		}
		if genericPendingEvidence.MatchString(statement) && !negatedPendingTail.MatchString(statement) {
			return true
		}
	}
	return false
}

// ReportLabels normalizes older agents' translated Missing label. Only whole
// field prefixes are replaced; deliveryCloseout still enforces a complete,
// final, unquoted report.
var ReportLabels = strings.NewReplacer("\n- 还缺：", "\n- Missing: ", "\n- 还缺:", "\n- Missing:") // i18n-ignore: legacy report field

// oneLine collapses whitespace, matching the root package's oneLine helper.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// DeclinesGap requires the named gap on the disposition line: a generic
// no-follow-up statement must not erase a different missing check. Text after
// the named gap must give the rationale.
func DeclinesGap(text, gap string) bool {
	gap = strings.ToLower(oneLine(gap))
	if gap == "" {
		return false
	}
	for _, line := range strings.Split(text, "\n") {
		line = strings.ToLower(strings.TrimLeft(strings.TrimSpace(line), "-* "))
		for _, prefix := range []string{"no follow-up:", "不做：", "不做:"} { // i18n-ignore: existing explicit supervisor disposition labels
			if disposition, ok := strings.CutPrefix(line, prefix); ok {
				rationale, namesGap := strings.CutPrefix(strings.TrimSpace(disposition), gap)
				if !namesGap || rationale == "" {
					continue
				}
				first := []rune(rationale)[0]
				if !unicode.IsSpace(first) && !unicode.IsPunct(first) {
					continue
				}
				rationale = strings.TrimLeftFunc(rationale, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsPunct(r) })
				for _, label := range []string{"reason:", "reason：", "理由:", "理由：", "原因:", "原因："} { // i18n-ignore: supervisor rationale labels
					if rest, ok := strings.CutPrefix(rationale, label); ok {
						rationale = rest
						break
					}
				}
				if strings.IndexFunc(rationale, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) >= 0 {
					return true
				}
			}
		}
	}
	return false
}
