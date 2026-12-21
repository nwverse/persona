package memorydream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/spaceborrow"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// rulesMaxPriority mirrors rulebooks.dreamCandidateMaxPriority: induced candidates stay below the hard-snapshot
// threshold and are never force-injected as ≥90 hard rules without an owner edit.
const rulesMaxPriority = 89

// RulesSwitchKey is the opt-in store setting for inducing rulebook candidates from owner corrections. It lives in the
// component's own settings key (the same string as settings.MemoryDreamRulesKey) rather than the root Settings profile,
// so the root package needs no new profile field. Unset or unreadable defaults to off.
const RulesSwitchKey = "assistant.memory_dreaming_rules"

// rulesEnabled reads the opt-in switch from the component store. Failing closed keeps the induction pass off.
func rulesEnabled(ctx context.Context, store Store) bool {
	if store == nil {
		return false
	}
	var on bool
	ok, err := store.Setting(ctx, RulesSwitchKey, &on)
	if err != nil || !ok {
		return false
	}
	return on
}

// RulesProgressKey is the per-session watermark for the rule induction pass, distinct from the preference note
// watermark and from other sessions.
func RulesProgressKey(session string) string {
	return "assistant.memory_dream_rules." + session
}

type ruleInductionMessage struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

type ruleInductionInput struct {
	Rulebooks []string               `json:"rulebooks"`
	Messages  []ruleInductionMessage `json:"messages"`
}

type ruleInductionResult struct {
	Candidates []assistantwire.MemoryDreamRuleCandidate `json:"candidates"`
}

// generateRuleCandidates runs the single kb-tier model call that induces structured candidates.
func generateRuleCandidates(ctx context.Context, model memoryDreamJSONModel, input string) ([]assistantwire.MemoryDreamRuleCandidate, error) {
	var result ruleInductionResult
	if err := model.JSONMax(ctx, prompts.RenderMemoryDreamRules(), input, 2000, &result); err != nil {
		return nil, err
	}
	return result.Candidates, nil
}

// ruleKeyPattern is the same stable-key shape the ledger validates (db.ruleKeyPattern), kept local so the component
// does not depend on an unexported db regex.
func validRuleKey(key string) bool {
	if len(key) < 2 || len(key) > 80 {
		return false
	}
	first := key[0]
	if !(first >= 'a' && first <= 'z' || first >= '0' && first <= '9') {
		return false
	}
	for i := 1; i < len(key); i++ {
		c := key[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-') {
			return false
		}
	}
	return true
}

// sanitizeRuleKey coerces a model-provided key into the ledger's stable-key shape.
func sanitizeRuleKey(key string) string {
	key = strings.ToLower(strings.TrimSpace(key))
	var b strings.Builder
	for _, r := range key {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '.', r == '-':
			b.WriteRune(r)
		case r == ' ' || r == ':':
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "._-")
	if len(out) > 80 {
		out = out[:80]
	}
	return out
}

// validateRuleCandidates keeps only candidates that target a configured rulebook, carry a stable key and a quote that
// matches a collected source message verbatim. The evidence gate is strict: an unattributable rule is dropped, never
// proposed.
func validateRuleCandidates(
	candidates []assistantwire.MemoryDreamRuleCandidate,
	slugs map[string]bool,
	originals map[string]string,
) []assistantwire.MemoryDreamRuleCandidate {
	out := make([]assistantwire.MemoryDreamRuleCandidate, 0, len(candidates))
	seen := map[string]bool{}
	for _, cand := range candidates {
		slug := strings.TrimSpace(cand.RulebookSlug)
		if !slugs[slug] {
			continue
		}
		key := sanitizeRuleKey(cand.Key)
		if !validRuleKey(key) {
			continue
		}
		compact := strings.TrimSpace(cand.CompactText)
		quote := strings.TrimSpace(cand.SourceQuote)
		if compact == "" || len([]rune(compact)) > 400 || len(quote) < 8 || len(quote) > 500 {
			continue
		}
		if !quoteMatches(quote, cand.SourceMessageID, originals) {
			continue
		}
		cand.RulebookSlug = slug
		cand.Key = key
		cand.CompactText = compact
		cand.SourceQuote = quote
		if cand.Priority < 0 {
			cand.Priority = 0
		}
		if cand.Priority > rulesMaxPriority {
			cand.Priority = rulesMaxPriority
		}
		identity := slug + ":" + key
		if seen[identity] {
			continue
		}
		seen[identity] = true
		out = append(out, cand)
	}
	return out
}

// quoteMatches reports whether quote is a verbatim substring of the named message, or of any collected message when
// the model's message id is missing or drifted.
func quoteMatches(quote, messageID string, originals map[string]string) bool {
	if text, ok := originals[strings.TrimSpace(messageID)]; ok && strings.Contains(text, quote) {
		return true
	}
	for _, text := range originals {
		if strings.Contains(text, quote) {
			return true
		}
	}
	return false
}

// enqueueRuleCandidates turns validated candidates into pending rule_candidate proposals. Dedupe/merge happens in the
// proposal store by (rulebook, key).
func enqueueRuleCandidates(
	ctx context.Context,
	st Store,
	candidates []assistantwire.MemoryDreamRuleCandidate,
	session, machine, assistant string,
	originals map[string]string,
	now time.Time,
) error {
	ps := ProposalsAt(st)
	for i, cand := range candidates {
		messageID := strings.TrimSpace(cand.SourceMessageID)
		if _, ok := originals[messageID]; !ok {
			// Anchor the source to the message that actually contains the quote when the id drifted.
			for id, text := range originals {
				if strings.Contains(text, cand.SourceQuote) {
					messageID = id
					break
				}
			}
		}
		sourceIDs := []string{}
		if messageID != "" {
			sourceIDs = append(sourceIDs, messageID)
		}
		lang := outboundvoice.DetectProposalLang(cand.CompactText, cand.FullText, "")
		rec := assistantwire.MemoryDreamProposalRecord{
			MemoryDreamProposal: assistantwire.MemoryDreamProposal{
				ID:            assistantwire.MemoryDreamProposalID(fmt.Sprintf("%013d-%s-%d", now.UTC().UnixMilli(), randomHex(6), i)),
				Scope:         assistantwire.MemoryDreamProposalScopeRuleCandidate,
				Status:        assistantwire.MemoryDreamProposalStatusPending,
				EntityKey:     cand.RulebookSlug + ":" + cand.Key,
				EntityLabel:   cand.CompactText,
				EntityKind:    assistantwire.MemoryDreamProposalEntityKindGlobal,
				Lang:          lang,
				After:         cand.CompactText,
				Summary:       cand.CompactText,
				Sources:       conversationSources(target{machine: machine, session: session, assistant: assistant}, sourceIDs),
				CreatedAt:     now.UTC().Format(time.RFC3339),
				RuleCandidate: &cand,
			},
		}
		if _, _, err := ps.UpsertPending(ctx, rec); err != nil {
			return err
		}
	}
	return nil
}

// memoryDreamRules runs the opt-in correction→rule-candidate induction for one session. It is invoked after the
// preference pass and uses its own watermark, so neither pass blocks the other.
func (c *Component) memoryDreamRules(ctx context.Context, b Binding, machine, session string, st Store) {
	if !rulesEnabled(ctx, st) || b.ruleSlugs == nil {
		return
	}
	slugs := b.ruleSlugs(ctx)
	if len(slugs) == 0 {
		return
	}
	key := RulesProgressKey(session)
	var progress Progress
	if _, err := st.Setting(ctx, key, &progress); err != nil {
		c.host.Logf("memory dreaming: read rule progress: %v", err)
		return
	}
	if !progress.CheckedAt.IsZero() && time.Now().Before(progress.CheckedAt.Add(Interval)) {
		return
	}
	if progress.Machine != machine || progress.Session != session {
		progress.Seq, progress.History = 0, ""
	}
	dh := dreamHost{c, b}
	page, err := dh.Recent(ctx, machine, session)
	if err != nil {
		c.host.Logf("memory dreaming: rule recent: %v", err)
		return
	}
	if page.History != "" {
		if progress.History != "" && progress.History != page.History {
			progress.Seq = 0
		}
		progress.History = page.History
	}
	batch := collectMessages(spaceborrow.Without(session, page.Items), progress.Seq, dh.Message)
	now := time.Now().UTC()
	progress.Machine, progress.Session, progress.CheckedAt = machine, session, now
	if len(batch.messages) == 0 {
		progress.Seq = batch.seq
		_ = st.PutSetting(ctx, key, progress)
		return
	}
	originals := make(map[string]string, len(batch.sources))
	msgs := make([]ruleInductionMessage, 0, len(batch.sources))
	for _, src := range batch.sources {
		if src.ID != "" {
			originals[src.ID] = src.original
			msgs = append(msgs, ruleInductionMessage{ID: src.ID, Text: src.Text})
		}
	}
	slugsSet := make(map[string]bool, len(slugs))
	for _, s := range slugs {
		slugsSet[s] = true
	}
	// Persist the daily check timestamp before the model call, matching the preference pass: a model failure must not
	// make every five-minute tick retry and spend the model budget. Seq only advances after the candidates are enqueued.
	if err := st.PutSetting(ctx, key, progress); err != nil {
		c.host.Logf("memory dreaming: save rule progress: %v", err)
		return
	}
	inputJSON, _ := json.Marshal(ruleInductionInput{Rulebooks: slugs, Messages: msgs})
	candidates, err := generateRuleCandidates(ctx, c.host.Models().PurposeModel("kb"), string(inputJSON))
	if err != nil {
		c.host.Logf("memory dreaming: rule induction model: %v", err)
		return
	}
	valid := validateRuleCandidates(candidates, slugsSet, originals)
	if err := enqueueRuleCandidates(ctx, st, valid, session, machine, c.host.ManagerID(), originals, now); err != nil {
		c.host.Logf("memory dreaming: enqueue rule candidates: %v", err)
		return
	}
	progress.Seq = batch.seq
	if err := st.PutSetting(ctx, key, progress); err != nil {
		c.host.Logf("memory dreaming: save rule progress: %v", err)
	}
}

// RuleCandidateWriter applies an approved candidate through the rulebooks component.
type RuleCandidateWriter func(context.Context, assistantwire.MemoryDreamRuleCandidate, time.Time, string) error

// ApproveRuleCandidate runs the claimed rule_candidate proposal through the managed rulebook ledger and settles the
// proposal. Unlike style/boundary approvals it does not open a memory-dream journal run: the ledger write is its own
// durable transaction with its own supersede chain, and a journal run here would make recovery replay the rule as a
// dreaming.md change. The claim (ClaimApplying) already fenced concurrent approvals.
func ApproveRuleCandidate(
	ctx context.Context,
	st Store,
	rec assistantwire.MemoryDreamProposalRecord,
	runID assistantwire.MemoryDreamOperationID,
	now time.Time,
	write RuleCandidateWriter,
) (assistantwire.MemoryDreamProposalDecisionResponse, error) {
	ps := ProposalsAt(st)
	release := func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_ = ps.ReleaseApplying(rctx, rec.ID, runID)
	}
	if rec.RuleCandidate == nil || write == nil {
		release()
		return assistantwire.MemoryDreamProposalDecisionResponse{}, ErrProposalConflict
	}
	if err := write(ctx, *rec.RuleCandidate, now, string(runID)); err != nil {
		release()
		if errors.Is(err, ErrProposalConflict) {
			return assistantwire.MemoryDreamProposalDecisionResponse{}, ErrProposalConflict
		}
		return assistantwire.MemoryDreamProposalDecisionResponse{}, err
	}
	settled, err := ps.SettleFromRun(ctx, rec.ID, runID, now.UTC())
	if err != nil {
		return assistantwire.MemoryDreamProposalDecisionResponse{}, err
	}
	return assistantwire.MemoryDreamProposalDecisionResponse{Proposal: settled.MemoryDreamProposal}, nil
}

// RejectRuleCandidate settles a rule_candidate proposal rejected by the owner. It writes no style watermark because the
// rule induction pass keeps its own per-session progress.
func RejectRuleCandidate(
	ctx context.Context,
	st Store,
	id assistantwire.MemoryDreamProposalID,
	now time.Time,
) (assistantwire.MemoryDreamProposalDecisionResponse, error) {
	settled, err := ProposalsAt(st).Settle(
		ctx, id, assistantwire.MemoryDreamProposalStatusRejected, now.UTC(), "", "", nil,
	)
	if err != nil {
		return assistantwire.MemoryDreamProposalDecisionResponse{}, err
	}
	return assistantwire.MemoryDreamProposalDecisionResponse{Proposal: settled.MemoryDreamProposal}, nil
}
