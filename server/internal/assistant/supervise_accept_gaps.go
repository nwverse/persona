package assistant

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/assistant/acceptlanding"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// Evidence must explicitly name unfinished verification; ordinary negative research findings
// and quoted historical prose are not completion signals.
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

// Evaluate each statement separately: an explicit negation such as "No tests pending"
// must not hide a real pending status in the next statement.
func acceptanceEvidenceHasGap(text string) bool {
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

// Older agents used a translated Missing label. Normalize only whole field prefixes;
// deliveryCloseout still enforces a complete, final, unquoted report.
var acceptanceReportLabels = strings.NewReplacer("\n- 还缺：", "\n- Missing: ", "\n- 还缺:", "\n- Missing:") // i18n-ignore: legacy report field

const (
	acceptanceGapCriterionSource = "unmet criterion"
	acceptanceGapEvidenceSource  = "check evidence"
	acceptanceGapMissingSource   = "Closeout Missing"
	acceptanceGapWaitingSource   = "Closeout Waiting"
)

// acceptanceGap keeps the unstable report text together with the check and, when
// available, the current done_when criterion that gives it a stable identity.
type acceptanceGap struct {
	Text       string
	Criterion  string
	CheckIndex int
	Source     string
}

// acceptanceGapDisposition is the supervisor's deferred-scope hand-off. Follow-up
// existence and linkage are enforced again by the review write boundary.
type acceptanceGapDisposition struct {
	scope         string
	followUpID    string
	followUp      Todo
	followUpKnown bool
	doneWhen      []string
}

func (s *Service) acceptanceGapDisposition(doneWhen []string, scope, followUpID string) acceptanceGapDisposition {
	d := acceptanceGapDisposition{scope: scope, followUpID: followUpID, doneWhen: doneWhen}
	if followUpID != "" {
		d.followUp, d.followUpKnown = s.todoNow(followUpID)
	}
	return d
}

func checkAcceptanceGap(check assistantwire.ReviewCheck, index int, doneWhen []string) (acceptanceGap, bool) {
	criterion := stableAcceptanceCriterion(check.Criterion, doneWhen)
	switch {
	case !check.Met:
		return acceptanceGap{Text: check.Criterion, Criterion: criterion, CheckIndex: index + 1, Source: acceptanceGapCriterionSource}, true
	case acceptanceEvidenceHasGap(check.Evidence):
		return acceptanceGap{Text: check.Evidence, Criterion: criterion, CheckIndex: index + 1, Source: acceptanceGapEvidenceSource}, true
	default:
		return acceptanceGap{}, false
	}
}

// stableAcceptanceCriterion only adopts a criterion from the current ledger. A
// caller cannot make arbitrary evidence easier to defer by renaming its check.
func stableAcceptanceCriterion(criterion string, doneWhen []string) string {
	key := acceptanceNormalizedWords(criterion)
	if key == "" {
		return ""
	}
	for _, current := range doneWhen {
		if acceptanceNormalizedWords(current) == key {
			return current
		}
	}
	return ""
}

// acceptedGapError guards concrete unfinished-work signals even when model-led review
// accepts a short note. Dispositions are recorded in the review, not inferred from optimism.
func (s *Service) acceptedGapError(ctx context.Context, t Todo, checks []assistantwire.ReviewCheck, note, reason string, disposition acceptanceGapDisposition) error {
	var gaps []acceptanceGap
	for i, check := range checks {
		if gap, ok := checkAcceptanceGap(check, i, disposition.doneWhen); ok {
			gaps = append(gaps, gap)
		}
	}
	for _, agent := range t.Agents {
		if agent.ReleasedAt != nil || agent.DismissedAt != nil {
			continue
		}
		readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		// Apply the same task attribution as reportedTaskPR: a latest turn that
		// answers another request, a peer/side/injected exchange, or a reply older
		// than the link is not this task's report and cannot gate it. Unlike the PR
		// reader, re-fetch a clipped final report in full so a Missing/Waiting line
		// past the preview limit is still seen (ARK review #21629).
		items, _, _, attributed := s.attributedTaskTurn(readCtx, t, agent)
		var answer string
		if attributed {
			_, preview := turnread.Exchange(items)
			answer = s.taskAnswer(readCtx, agent.MachineID, agent.SessionID, items, preview)
		}
		cancel()
		if !attributed {
			continue
		}
		if report := deliveryCloseout(acceptanceReportLabels.Replace(answer)); report != "" {
			if c, _, ok := closeout.Parse(report); ok {
				// An outstanding Closeout Waiting line is the same hand-off signal as
				// Missing: bare acceptance must name a disposition for it too (#21629).
				if c.Missing != "" {
					gaps = append(gaps, acceptanceGap{Text: c.Missing, Source: acceptanceGapMissingSource})
				}
				if c.Waiting != "" {
					gaps = append(gaps, acceptanceGap{Text: c.Waiting, Source: acceptanceGapWaitingSource})
				}
			}
		}
	}
	// The existing write-boundary guard validates that this follow-up is open and linked.
	for _, gap := range gaps {
		if disposition.covers(gap) {
			continue
		}
		if !reviewDeclinesGap(note+"\n"+reason, gap.Text) {
			location := gap.Source
			if gap.CheckIndex > 0 {
				location = fmt.Sprintf("%s, check %d", gap.Source, gap.CheckIndex)
			}
			criterionHint := ""
			if gap.Criterion != "" && acceptanceNormalizedWords(gap.Criterion) != acceptanceNormalizedWords(gap.Text) {
				criterionHint = fmt.Sprintf(" For this check, deferred_scope may name its current criterion %q instead of unstable or clipped evidence text.", clip(gap.Criterion, 300))
			}
			return fmt.Errorf("bare accepted refused: outstanding acceptance gap (%s) %q. Use rework, needs_user, deferred_scope naming the criterion or the linked follow-up's title/scope with an open linked follow_up_todo_id, or record No follow-up: <exact gap>. <reason> in note.%s nothing was written", location, clip(gap.Text, 300), criterionHint)
		}
	}
	return nil
}

// Require the named gap on the disposition line: a generic no-follow-up statement
// must not erase a different missing check. Text after the named gap must give the rationale.
func reviewDeclinesGap(text, gap string) bool {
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

// covers reports whether the supervisor named this gap through the deferred
// scope. An ID alone never covers a gap, and the no-follow-up rationale path is
// deliberately unchanged: it still has to quote the exact unstable gap text.
func (d acceptanceGapDisposition) covers(gap acceptanceGap) bool {
	if d.followUpID == "" || strings.TrimSpace(d.scope) == "" {
		return false
	}
	// Preserve the original exact, case-insensitive one-line behavior.
	if strings.Contains(strings.ToLower(oneLine(d.scope)), strings.ToLower(oneLine(gap.Text))) {
		return true
	}
	if gap.Criterion != "" && acceptanceTextMentions(d.scope, gap.Criterion) {
		return true
	}
	if !d.followUpKnown {
		return false
	}
	for _, part := range acceptanceFollowUpParts(d.followUp) {
		if !acceptanceTextsCorrespond(d.scope, part) {
			continue
		}
		if acceptanceTextsCorrespond(gap.Text, part) || gap.Criterion != "" && acceptanceTextsCorrespond(gap.Criterion, part) {
			return true
		}
	}
	return false
}

// acceptanceTextMentions is a normalized phrase test. Punctuation and spacing
// may differ, but a short Latin word must match on a token boundary.
func acceptanceTextMentions(text, phrase string) bool {
	haystack := acceptanceNormalizedWords(text)
	needle := acceptanceNormalizedWords(phrase)
	if haystack == "" || needle == "" {
		return false
	}
	for start := 0; ; {
		at := strings.Index(haystack[start:], needle)
		if at < 0 {
			return false
		}
		at += start
		end := at + len(needle)
		beforeOK := at == 0 || !acceptanceASCIIWord(haystack[at-1]) || !acceptanceASCIIWord(needle[0])
		afterOK := end == len(haystack) || !acceptanceASCIIWord(haystack[end]) || !acceptanceASCIIWord(needle[len(needle)-1])
		if beforeOK && afterOK {
			return true
		}
		start = at + 1
		if start >= len(haystack) {
			return false
		}
	}
}

func acceptanceASCIIWord(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= '0' && b <= '9'
}

func acceptanceNormalizedWords(text string) string {
	var b strings.Builder
	space := false
	flushSpace := func() {
		if space && b.Len() > 0 {
			b.WriteByte(' ')
			space = false
		}
	}
	for _, r := range strings.ToLower(text) {
		switch {
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			flushSpace()
			b.WriteRune(r)
		default:
			space = true
		}
	}
	return strings.TrimSpace(b.String())
}

// acceptanceTextsCorrespond accepts the same normalized text or substantial
// overlap of distinctive tokens. At least two tokens must agree, so one shared
// keyword cannot connect unrelated scope, follow-up and gap prose.
func acceptanceTextsCorrespond(a, b string) bool {
	na, nb := acceptanceNormalizedWords(a), acceptanceNormalizedWords(b)
	if na == "" || nb == "" {
		return false
	}
	if na == nb {
		return true
	}
	ta, tb := acceptanceTextTokens(a), acceptanceTextTokens(b)
	if len(ta) == 0 || len(tb) == 0 {
		return false
	}
	shared := 0
	for token := range ta {
		if _, ok := tb[token]; ok {
			shared++
		}
	}
	if shared < 2 {
		return false
	}
	small := min(len(ta), len(tb))
	if shared == small {
		// Every distinctive token of the shorter side is present. The longer side
		// may add words such as "sign-off" or "real release".
		return true
	}
	return float64(shared)/float64(small) >= 0.5
}

var acceptanceGenericTokens = map[string]struct{}{
	"a": {}, "an": {}, "and": {}, "are": {}, "as": {}, "at": {}, "be": {}, "by": {},
	"check": {}, "checks": {}, "complete": {}, "completed": {}, "done": {}, "evidence": {},
	"for": {}, "from": {}, "in": {}, "into": {}, "is": {}, "it": {}, "missing": {},
	"not": {}, "of": {}, "on": {}, "or": {}, "pending": {}, "remaining": {}, "report": {},
	"still": {}, "task": {}, "tasks": {}, "that": {}, "the": {}, "this": {}, "to": {},
	"up": {}, "waiting": {}, "when": {}, "with": {}, "work": {},
}

func acceptanceTextTokens(text string) map[string]struct{} {
	tokens := map[string]struct{}{}
	var latin strings.Builder
	flushLatin := func() {
		word := latin.String()
		if len(word) >= 2 {
			if _, generic := acceptanceGenericTokens[word]; !generic {
				tokens[word] = struct{}{}
			}
		}
		latin.Reset()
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
	for _, r := range strings.ToLower(text) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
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

func acceptanceFollowUpParts(followUp Todo) []string {
	parts := []string{}
	if strings.TrimSpace(followUp.Title) != "" {
		parts = append(parts, followUp.Title)
	}
	for _, line := range strings.FieldsFunc(followUp.Notes, func(r rune) bool {
		return r == '\n' || r == '\r' || r == ';' || r == '；' || r == '.' || r == '。' || r == '!' || r == '！' || r == '?' || r == '？'
	}) {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "-*#0123456789.)、 "))
		if line != "" {
			parts = append(parts, line)
		}
	}
	return parts
}

// Deferred or explicitly declined checks remain unmet in the persisted review. Only
// their acceptance-proof requirement is settled; unrelated criteria still need proof.
func completeGapReviewCriteriaError(doneWhen []string, checks []assistantwire.ReviewCheck, note, reason string, disposition acceptanceGapDisposition) error {
	proof := slices.Clone(checks)
	for i, check := range proof {
		gap, unfinished := checkAcceptanceGap(check, i, doneWhen)
		if unfinished && (disposition.covers(gap) || reviewDeclinesGap(note+"\n"+reason, gap.Text)) {
			// Validate shape/coverage with the disposition as proof. Never persist this copy:
			// the original unmet check and its evidence remain in the review audit.
			proof[i].Met = true
			proof[i].Evidence = "Explicit gap disposition recorded in the review"
		}
	}
	return taskapp.CompleteReviewCriteriaError(doneWhen, proof)
}

func (s *Service) acceptLandingGuards(ctx context.Context, t Todo, a taskReviewArgs, checks []ReviewCheck) error {
	cfg := s.settings(ctx)
	on := func(p *bool) bool { return p != nil && *p }
	brief, _ := s.committedBriefOfTodo(t.ID)
	links := make([]string, len(a.Links))
	for i, l := range a.Links {
		links[i] = l.URL
	}
	facts := func(rep string, items []proto.Item, code bool) acceptlanding.ReviewFacts {
		return acceptlanding.ReviewFacts{TaskID: t.ID, Goal: brief.Goal, CompletionMode: brief.CompletionModeNow, TaskPRURL: t.PRURL, Link: a.Link, Links: links, Checks: checks, Note: a.Note, Reason: a.Reason, DeferredScope: a.DeferredScope, FollowUpTodoID: a.FollowUpTodoID, Report: rep, TurnItems: items, CodeContext: code, PRURLPattern: ciPRURL.MatchString, OtherReviewLink: otherReviewLink, Clip: clip}
	}
	if on(cfg.AcceptGoalLandingCheck) {
		if err := acceptlanding.G1Refusal(facts("", nil, false), true); err != nil {
			return err
		}
	}
	if on(cfg.AcceptUnlandedFollowupRequired) || on(cfg.HandoffRequiresStructure) {
		rep, items := s.landingReportItems(ctx, t)
		if on(cfg.AcceptUnlandedFollowupRequired) {
			criteria := []string{}
			if t.Supervision != nil {
				for _, c := range t.Supervision.Criteria {
					criteria = append(criteria, c.Criterion)
				}
			}
			rp, _, _, _, _ := s.todoLinkedDeliveryRefs(context.Background(), t.ID, t.PRURL)
			code := acceptlanding.CodeContext(brief.Goal, criteria, t.PRURL, t.PRs, len(rp))
			if err := acceptlanding.G2Refusal(facts(rep, nil, code), true); err != nil {
				return err
			}
		}
		if on(cfg.HandoffRequiresStructure) {
			if err := acceptlanding.G3Refusal(facts(rep, items, false), true); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) landingReportItems(ctx context.Context, t Todo) (string, []proto.Item) {
	for _, ag := range t.Agents {
		if ag.ReleasedAt != nil || ag.DismissedAt != nil {
			continue
		}
		c, cancel := context.WithTimeout(ctx, 2*time.Second)
		items, _, _, ok := s.attributedTaskTurn(c, t, ag)
		ans := ""
		if ok {
			_, prev := turnread.Exchange(items)
			ans = s.taskAnswer(c, ag.MachineID, ag.SessionID, items, prev)
		}
		cancel()
		if ok {
			return deliveryCloseout(acceptanceReportLabels.Replace(ans)), items
		}
	}
	return "", nil
}
