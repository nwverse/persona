package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

type proposedRuleListItem struct {
	RuleID           string         `json:"rule_id"`
	Revision         uint64         `json:"revision"`
	Text             string         `json:"text"`
	OwnerDays        int            `json:"owner_days"`
	LatestOwnerDay   string         `json:"latest_owner_day"`
	Suggestion       map[string]any `json:"suggestion"`
	SuggestionReason string         `json:"suggestion_reason"`
}

type correctionListResp struct {
	State              string                 `json:"state"`
	Total              int                    `json:"total"`
	Count              int                    `json:"count"`
	Items              []map[string]any       `json:"items"`
	ProposedRulesTotal int                    `json:"proposed_rules_total"`
	ProposedRulesCount int                    `json:"proposed_rules_count"`
	ProposedRules      []proposedRuleListItem `json:"proposed_rules"`
}

func verifiedOwnerEv(day, ref, quote string) entry.Evidence {
	return entry.Evidence{
		Source: entry.SrcAssistant, Ref: ref, Day: day,
		Who: entry.WhoSelf, Role: "user", Speaker: norm.Me,
		Authority: entry.AuthDirectSelfStatement, SessionClass: entry.SessionDirectHuman,
		Quote: quote,
	}
}

func proposedTestEntry(id string, evs ...entry.Evidence) *entry.Entry {
	last := ""
	for _, ev := range evs {
		if ev.Day > last {
			last = ev.Day
		}
	}
	return &entry.Entry{
		ID: id, Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
		Text: "Verify every synthetic package checksum before publishing " + id,
		Last: last, Updated: last + "T08:00:00Z", Evidence: evs,
	}
}

func safeProposedRule(id, text string, evidenceIDs ...string) *ledger.LedgerRule {
	r := dispRule(id, ledger.StatusProposed)
	r.Text = text
	r.CompactText = text
	r.PermissionPolarity = ledger.PermissionRestrictOrVerify
	r.EvidenceIDs = evidenceIDs
	r.Revision = 2
	return r
}

func callCorrectionList(t *testing.T, a *app, args correctionListArgs) (correctionListResp, string) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	text, err := a.callTool(context.Background(), "enkeep_correction_list", raw)
	if err != nil {
		t.Fatalf("enkeep_correction_list(%s): %v", raw, err)
	}
	var out correctionListResp
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("decode response: %v\n%s", err, text)
	}
	return out, text
}

func TestCorrectionListProposedOwnerRulesFiltersAndSorts(t *testing.T) {
	entries := map[string]*entry.Entry{}
	addEntry := func(e *entry.Entry) string {
		entries[e.ID] = e
		return e.ID
	}

	// 1. Positive: 5 verified owner days + later dispatched/scheduled days that must not count.
	eFive := proposedTestEntry("e-five",
		verifiedOwnerEv("2026-12-01", "chats/synth-a", "Verify every synthetic build checksum before upload"),
		verifiedOwnerEv("2026-12-02", "chats/synth-a", "Always verify synthetic checksums before upload"),
		verifiedOwnerEv("2026-12-05", "chats/synth-b", "Check synthetic checksum before release"),
		verifiedOwnerEv("2026-12-09", "chats/synth-b", "Do not skip synthetic checksum verification"),
		verifiedOwnerEv("2026-12-14", "chats/synth-c", "Run checksum verification first"),
		// Non-owner / dispatched / scheduled later days must not inflate owner_days or latest_owner_day.
		entry.Evidence{Source: entry.SrcAgent, Ref: "agents/host-a/ses-dispatched", Day: "2026-12-28",
			Who: entry.WhoSelf, Role: "user", Speaker: norm.Me, Authority: entry.AuthDirectSelfStatement,
			SessionClass: entry.SessionDispatchedTask, Quote: "Synthetic dispatched prompt"},
		entry.Evidence{Source: entry.SrcAgent, Ref: "cron/daily-digest", Day: "2026-12-29",
			Who: entry.WhoSelf, Role: "user", Speaker: norm.Me, Authority: entry.AuthDirectSelfStatement,
			SessionClass: entry.SessionScheduled, Quote: "Synthetic scheduled template"},
	)
	eFive.MapSuggestion = &entry.LedgerMapSuggestion{Action: "attach", RuleID: "lr-active-target", Day: "2026-12-28"}
	rFive := safeProposedRule("lr-five-days", "Verify synthetic build checksums before publishing.", addEntry(eFive))

	// 2. Positive: 3 verified owner days, newer latest day, no existing destination suggestion.
	eThreeNew := proposedTestEntry("e-three-new",
		verifiedOwnerEv("2026-12-03", "chats/synth-a", "Keep synthetic release notes concise"),
		verifiedOwnerEv("2026-12-11", "chats/synth-b", "Keep synthetic release notes short"),
		verifiedOwnerEv("2026-12-20", "chats/synth-c", "Write brief synthetic release notes"),
	)
	rThreeNew := safeProposedRule("lr-three-newer", "Keep synthetic release notes concise and factual.", addEntry(eThreeNew))

	// 3. Positive: 3 verified owner days (4 quotes across 3 days to verify day dedup), older latest day, new suggestion.
	eThreeOld := proposedTestEntry("e-three-old",
		verifiedOwnerEv("2026-12-01", "chats/synth-a", "Pin synthetic container digests"),
		verifiedOwnerEv("2026-12-01", "chats/synth-b", "Pin synthetic container digests again"),
		verifiedOwnerEv("2026-12-04", "chats/synth-b", "Always pin synthetic container digests"),
		verifiedOwnerEv("2026-12-10", "chats/synth-c", "Use pinned synthetic container digests"),
	)
	eThreeOld.LedgerRef = "lr-three-older"
	eThreeOld.MapSuggestion = &entry.LedgerMapSuggestion{Action: "new", Day: "2026-12-10"}
	rThreeOld := safeProposedRule("lr-three-older", "Pin synthetic container digests in manifests.", addEntry(eThreeOld))

	// Negative 1: only 2 distinct verified owner days (even with 4 quotes).
	eTwo := proposedTestEntry("e-two",
		verifiedOwnerEv("2026-12-01", "chats/synth-a", "Check synthetic lint before push"),
		verifiedOwnerEv("2026-12-01", "chats/synth-b", "Check synthetic lint before push"),
		verifiedOwnerEv("2026-12-02", "chats/synth-a", "Run synthetic lint before push"),
		verifiedOwnerEv("2026-12-02", "chats/synth-b", "Run synthetic lint before push"),
	)
	rTwo := safeProposedRule("lr-neg-two-days", "Run synthetic lint checks before pushing.", addEntry(eTwo))

	// Negative 2a: dispatched-task prompt days (1 verified owner day + 4 dispatched days via both ev.SessionClass and SeenSessions).
	eDispatched := proposedTestEntry("e-dispatched",
		verifiedOwnerEv("2026-12-01", "chats/synth-a", "Follow synthetic review steps"),
		entry.Evidence{Source: entry.SrcAgent, Ref: "agents/host-a/ses-by-persona", Day: "2026-12-02",
			Who: entry.WhoSelf, Role: "user", Speaker: norm.Me, Authority: entry.AuthDirectSelfStatement,
			SessionClass: entry.SessionDirectHuman, Quote: "Synthetic dispatched notice"},
		entry.Evidence{Source: entry.SrcAgent, Ref: "agents/host-a/ses-worktree", Day: "2026-12-03",
			Who: entry.WhoSelf, Role: "user", Speaker: norm.Me, Authority: entry.AuthDirectSelfStatement,
			SessionClass: entry.SessionDirectHuman, Quote: "Synthetic task worktree prompt"},
		entry.Evidence{Source: entry.SrcAgent, Ref: "agents/host-a/ses-auto", Day: "2026-12-04",
			Who: entry.WhoSelf, Role: "user", Speaker: norm.Me, Authority: entry.AuthAutomatedDispatch,
			SessionClass: entry.SessionDispatchedTask, Quote: "Synthetic automated dispatch"},
		entry.Evidence{Source: entry.SrcAgent, Ref: "agents/host-a/ses-relay", Day: "2026-12-05",
			Who: entry.WhoSelf, Role: "user", Speaker: norm.Me, Authority: entry.AuthDirectSelfStatement,
			SessionClass: entry.SessionDirectHuman, Quote: "Synthetic relay prompt"},
	)
	rDispatched := safeProposedRule("lr-neg-dispatched", "Follow synthetic review checklist strictly.", addEntry(eDispatched))

	// Negative 2b: relayed / reported speech days (1 verified owner day + 3 relayed days).
	eRelayed := proposedTestEntry("e-relayed",
		verifiedOwnerEv("2026-12-01", "chats/synth-a", "Require synthetic signoff"),
		entry.Evidence{Source: entry.SrcAssistant, Ref: "chats/synth-a", Day: "2026-12-02",
			Who: entry.WhoSelf, Role: "user", Reported: true, Authority: entry.AuthReportedByOther,
			SessionClass: entry.SessionDirectHuman, Quote: "Synthetic reported line"},
		entry.Evidence{Source: entry.SrcAssistant, Ref: "chats/synth-b", Day: "2026-12-03",
			Who: entry.WhoSelf, Role: "other", Speaker: "Persona", Authority: entry.AuthDirectSelfStatement,
			SessionClass: entry.SessionDirectHuman, Quote: "Synthetic relayed line"},
		entry.Evidence{Source: entry.SrcAssistant, Ref: "chats/synth-c", Day: "2026-12-04",
			Who: "other", Role: "user", Authority: entry.AuthDirectSelfStatement,
			SessionClass: entry.SessionDirectHuman, Quote: "Synthetic third-party line"},
	)
	rRelayed := safeProposedRule("lr-neg-relayed", "Require synthetic signoff before archive.", addEntry(eRelayed))

	// Negative 2c: scheduled task template days (0 verified owner days + 4 scheduled days).
	eScheduled := proposedTestEntry("e-scheduled",
		entry.Evidence{Source: entry.SrcAgent, Ref: "cron/synth-nightly", Day: "2026-12-01",
			Who: entry.WhoSelf, Role: "user", Speaker: norm.Me, Authority: entry.AuthDirectSelfStatement,
			SessionClass: entry.SessionDirectHuman, Quote: "Synthetic cron template"},
		entry.Evidence{Source: entry.SrcAgent, Ref: "scheduled/synth-nightly", Day: "2026-12-02",
			Who: entry.WhoSelf, Role: "user", Speaker: norm.Me, Authority: entry.AuthDirectSelfStatement,
			SessionClass: entry.SessionDirectHuman, Quote: "Synthetic scheduled template"},
		entry.Evidence{Source: entry.SrcAgent, Ref: "agents/host-a/ses-cron", Day: "2026-12-03",
			Who: entry.WhoSelf, Role: "user", Speaker: norm.Me, Authority: entry.AuthDirectSelfStatement,
			SessionClass: entry.SessionDirectHuman, Quote: "Synthetic cron session"},
		entry.Evidence{Source: entry.SrcAgent, Ref: "agents/host-a/ses-cron", Day: "2026-12-04",
			Who: entry.WhoSelf, Role: "user", Speaker: norm.Me, Authority: entry.AuthDirectSelfStatement,
			SessionClass: entry.SessionScheduled, Quote: "Synthetic scheduled session"},
	)
	rScheduled := safeProposedRule("lr-neg-scheduled", "Export synthetic nightly digest at midnight.", addEntry(eScheduled))

	fourOwnerDays := func(prefix string) string {
		return addEntry(proposedTestEntry(prefix,
			verifiedOwnerEv("2026-12-01", "chats/synth-a", "Synthetic requirement "+prefix+" day 1"),
			verifiedOwnerEv("2026-12-02", "chats/synth-b", "Synthetic requirement "+prefix+" day 2"),
			verifiedOwnerEv("2026-12-03", "chats/synth-c", "Synthetic requirement "+prefix+" day 3"),
			verifiedOwnerEv("2026-12-04", "chats/synth-d", "Synthetic requirement "+prefix+" day 4"),
		))
	}

	// Negative 3a: superseded by a live rule.
	rSuperseded := safeProposedRule("lr-neg-superseded", "Use legacy synthetic archive layout.", fourOwnerDays("e-superseded"))
	rWinner := dispRule("lr-active-target", ledger.StatusActive)
	rWinner.Text = "Use current synthetic archive layout."
	rWinner.CompactText = rWinner.Text
	rWinner.PermissionPolarity = ledger.PermissionRestrictOrVerify
	rWinner.SupersedesRuleID = rSuperseded.ID
	rWinner.SupersedesRuleIDs = []string{rSuperseded.ID}
	rWinner.EvidenceIDs = []string{fourOwnerDays("e-winner")}

	// Negative 3b: tombstoned / marked wrong in ledger RejectedLineages.
	rTombstoned := safeProposedRule("lr-neg-tombstoned", "Verify synthetic tag format.", fourOwnerDays("e-tombstoned"))

	// Negative 3c: marked wrong via un-drained LiveDelta tombstone.
	eLiveWrong := fourOwnerDays("e-live-wrong")
	rLiveWrong := safeProposedRule("lr-neg-livedelta-wrong", "Verify synthetic label casing.", eLiveWrong)

	// Negative 4a: blocked by safety gate (permission_grant_or_relax).
	rGrant := safeProposedRule("lr-neg-grant", "Allow skipping synthetic approval checks.", fourOwnerDays("e-grant"))
	rGrant.PermissionPolarity = ledger.PermissionGrantOrRelax

	// Negative 4b: blocked by safety gate (non-global scope).
	rScoped := safeProposedRule("lr-neg-scoped", "Run synthetic fixture validator.", fourOwnerDays("e-scoped"))
	rScoped.Scope = "project:synthetic"

	// Negative 5: already active / hard / retired / merged rules.
	rHard := safeProposedRule("lr-neg-hard", "Never push synthetic secrets.", fourOwnerDays("e-hard"))
	rHard.Status = ledger.StatusHard
	rRetired := safeProposedRule("lr-neg-retired", "Verify synthetic legacy header.", fourOwnerDays("e-retired"))
	rRetired.Status = ledger.StatusRetired
	rMerged := safeProposedRule("lr-neg-merged", "Verify synthetic merged rule.", fourOwnerDays("e-merged"))
	rMerged.MergedInto = rWinner.ID

	a, st := newDispositionApp(t, entries,
		rFive, rThreeNew, rThreeOld,
		rTwo, rDispatched, rRelayed, rScheduled,
		rSuperseded, rWinner, rTombstoned, rLiveWrong,
		rGrant, rScoped, rHard, rRetired, rMerged,
	)
	st.Lock()
	st.S.SeenSessions = map[string]*store.SeenSession{
		"host-a/ses-by-persona": {ByPersona: true, FirstMsgOrigin: "notice"},
		"host-a/ses-worktree":   {Cwd: "/workspace/task-todo_1234"},
		"host-a/ses-relay":      {FirstMsgRelay: "persona_strong"},
		"host-a/ses-cron":       {SessionClass: entry.SessionScheduled},
	}
	st.Unlock()
	a.c.Publish()

	if err := a.ledgerHolder().Update(func(ls *ledger.State) (bool, error) {
		ls.AddLineageTombstone(entry.LineageTombstone{
			LedgerRef: rTombstoned.ID, MarkedBy: "user", MarkedAt: "2026-12-20T00:00:00Z", Reason: "synthetic mark wrong",
		})
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.LiveDelta().Append(store.LiveDeltaEvent{
		Kind: store.LiveDeltaMarkWrong, At: "2026-12-29T10:00:00Z", Day: "2026-12-29",
		TargetIDs: []string{eLiveWrong}, EvidenceIDs: []string{eLiveWrong}, MarkedBy: "user", Reason: "synthetic live wrong",
	}); err != nil {
		t.Fatal(err)
	}

	got, rawText := callCorrectionList(t, a, correctionListArgs{State: "pending", Limit: 50})
	if got.Total != 0 || got.Count != 0 || len(got.Items) != 0 {
		t.Fatalf("pending corrections contaminated: total=%d count=%d raw=%s", got.Total, got.Count, rawText)
	}
	if got.ProposedRulesTotal != 3 || got.ProposedRulesCount != 3 || len(got.ProposedRules) != 3 {
		t.Fatalf("proposed_rules total=%d count=%d items=%+v", got.ProposedRulesTotal, got.ProposedRulesCount, got.ProposedRules)
	}

	wantOrder := []struct {
		id, latest string
		days       int
	}{
		{"lr-five-days", "2026-12-14", 5},
		{"lr-three-newer", "2026-12-20", 3},
		{"lr-three-older", "2026-12-10", 3},
	}
	for i, w := range wantOrder {
		item := got.ProposedRules[i]
		if item.RuleID != w.id || item.OwnerDays != w.days || item.LatestOwnerDay != w.latest || item.Text == "" || item.Revision != 2 {
			t.Fatalf("proposed_rules[%d] = %+v, want id=%s days=%d latest=%s rev=2", i, item, w.id, w.days, w.latest)
		}
	}
	if got.ProposedRules[0].Suggestion == nil || got.ProposedRules[0].Suggestion["action"] != "merge" || got.ProposedRules[0].Suggestion["rule_id"] != "lr-active-target" {
		t.Fatalf("merge suggestion = %#v", got.ProposedRules[0].Suggestion)
	}
	if got.ProposedRules[1].Suggestion != nil || got.ProposedRules[1].SuggestionReason == "" {
		t.Fatalf("missing suggestion = %#v reason=%q", got.ProposedRules[1].Suggestion, got.ProposedRules[1].SuggestionReason)
	}
	if got.ProposedRules[2].Suggestion == nil || got.ProposedRules[2].Suggestion["action"] != "new" || got.ProposedRules[2].Suggestion["rule_id"] != "lr-three-older" {
		t.Fatalf("new suggestion = %#v", got.ProposedRules[2].Suggestion)
	}

	// Read-only invariant: proposed rules stay proposed with unchanged revision and never enter standing.
	for _, id := range []string{"lr-five-days", "lr-three-newer", "lr-three-older"} {
		r := a.ledgerSnapshot().Rules[id]
		if r.Status != ledger.StatusProposed || r.Revision != 2 {
			t.Fatalf("rule %s mutated by read-only list: status=%s rev=%d", id, r.Status, r.Revision)
		}
	}
	res, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 500, AsOfDay: "2026-12-29"})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range res.Entries {
		if e.Standing && slices.Contains([]string{"lr-five-days", "lr-three-newer", "lr-three-older"}, e.ID) {
			t.Fatalf("proposed rule %s leaked into standing entries", e.ID)
		}
	}
}

func TestCorrectionListProposedOwnerRulesPaginationAndPendingIsolation(t *testing.T) {
	pending := dispEntry("entry-pending-only", "2026-12-29")
	pending.Status = entry.Candidate
	entries := map[string]*entry.Entry{pending.ID: pending}

	var rules []*ledger.LedgerRule
	for i, days := range []int{6, 5, 4, 3} {
		eid := fmt.Sprintf("e-page-%d", i)
		var evs []entry.Evidence
		for d := 1; d <= days; d++ {
			evs = append(evs, verifiedOwnerEv(fmt.Sprintf("2026-12-%02d", d), fmt.Sprintf("chats/synth-%d", d), "Synthetic rule quote"))
		}
		entries[eid] = proposedTestEntry(eid, evs...)
		rules = append(rules, safeProposedRule(fmt.Sprintf("lr-page-%d", i), fmt.Sprintf("Synthetic proposed rule %d.", i), eid))
	}
	a, st := newDispositionApp(t, entries, rules...)

	p1, _ := callCorrectionList(t, a, correctionListArgs{State: "pending", Limit: 2, Offset: 0})
	_, traces := a.exitTraces(st.S)
	sum := memsrc.SummarizePendingCorrections(st.S, traces)
	if p1.Total != sum.Total || p1.Total != 1 || p1.Count != 1 {
		t.Fatalf("pending corrections total=%d count=%d summary=%+v", p1.Total, p1.Count, sum)
	}
	if p1.ProposedRulesTotal != 4 || p1.ProposedRulesCount != 2 || p1.ProposedRules[0].RuleID != "lr-page-0" || p1.ProposedRules[1].RuleID != "lr-page-1" {
		t.Fatalf("page 1 proposed = %+v", p1)
	}

	p2, _ := callCorrectionList(t, a, correctionListArgs{State: "pending", Limit: 2, Offset: 2})
	if p2.Total != 1 || p2.Count != 0 || p2.ProposedRulesTotal != 4 || p2.ProposedRulesCount != 2 || p2.ProposedRules[0].RuleID != "lr-page-2" || p2.ProposedRules[1].RuleID != "lr-page-3" {
		t.Fatalf("page 2 proposed = %+v", p2)
	}

	p3, _ := callCorrectionList(t, a, correctionListArgs{State: "pending", Limit: 2, Offset: 4})
	if p3.ProposedRulesTotal != 4 || p3.ProposedRulesCount != 0 || len(p3.ProposedRules) != 0 {
		t.Fatalf("page 3 proposed = %+v", p3)
	}

	_, decidedRaw := callCorrectionList(t, a, correctionListArgs{State: "decided", Limit: 10})
	if strings.Contains(decidedRaw, `"proposed_rules"`) {
		t.Fatalf("decided state must not include proposed_rules: %s", decidedRaw)
	}

	// Nil ledger still succeeds cleanly on state=pending.
	a.ledMu.Lock()
	a.led = nil
	a.ledMu.Unlock()
	noLed, _ := callCorrectionList(t, a, correctionListArgs{State: "pending", Limit: 10})
	if noLed.Total != 1 || noLed.ProposedRulesTotal != 0 || noLed.ProposedRulesCount != 0 {
		t.Fatalf("nil ledger pending response = %+v", noLed)
	}
}

func TestCorrectionListProposedOwnerRules25KScale(t *testing.T) {
	const totalEntries = 25000
	entries := make(map[string]*entry.Entry, totalEntries)
	for i := 0; i < totalEntries; i++ {
		id := fmt.Sprintf("e-bulk-%05d", i)
		entries[id] = &entry.Entry{
			ID: id, Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
			Text: "Synthetic bulk entry", Last: "2026-12-01", Updated: "2026-12-01T08:00:00Z",
		}
	}
	var rules []*ledger.LedgerRule
	for i := 0; i < 60; i++ {
		eid := fmt.Sprintf("e-bulk-%05d", i)
		var evs []entry.Evidence
		days := 3 + (i % 5)
		for d := 1; d <= days; d++ {
			evs = append(evs, verifiedOwnerEv(fmt.Sprintf("2026-12-%02d", d), fmt.Sprintf("chats/synth-%d", d), "Synthetic owner quote"))
		}
		entries[eid].Evidence = evs
		entries[eid].LedgerRef = fmt.Sprintf("lr-bulk-pass-%03d", i)
		rules = append(rules, safeProposedRule(entries[eid].LedgerRef, fmt.Sprintf("Verify synthetic bulk check %03d.", i), eid))
	}
	for i := 60; i < 160; i++ {
		eid := fmt.Sprintf("e-bulk-%05d", i)
		entries[eid].Evidence = []entry.Evidence{
			verifiedOwnerEv("2026-12-01", "chats/synth-a", "Synthetic 2-day quote"),
			verifiedOwnerEv("2026-12-02", "chats/synth-b", "Synthetic 2-day quote"),
		}
		rules = append(rules, safeProposedRule(fmt.Sprintf("lr-bulk-2d-%03d", i), fmt.Sprintf("Verify synthetic 2d check %03d.", i), eid))
	}
	for i := 160; i < 200; i++ {
		r := safeProposedRule(fmt.Sprintf("lr-bulk-active-%03d", i), fmt.Sprintf("Verify synthetic active check %03d.", i), fmt.Sprintf("e-bulk-%05d", i))
		r.Status = ledger.StatusActive
		rules = append(rules, r)
	}

	aBase, _ := newDispositionApp(t, entries)
	aFull, _ := newDispositionApp(t, entries, rules...)
	const runs = 5
	measure := func(a *app) (time.Duration, correctionListResp) {
		var total time.Duration
		var last correctionListResp
		for i := 0; i < runs; i++ {
			start := time.Now()
			last, _ = callCorrectionList(t, a, correctionListArgs{State: "pending", Limit: 50})
			total += time.Since(start)
		}
		return total / runs, last
	}
	baseAvg, _ := measure(aBase)
	fullAvg, last := measure(aFull)
	if last.ProposedRulesTotal != 60 || last.ProposedRulesCount != 50 || last.ProposedRules[0].OwnerDays != 7 {
		t.Fatalf("25k response total=%d count=%d top=%+v", last.ProposedRulesTotal, last.ProposedRulesCount, last.ProposedRules[0])
	}
	t.Logf("METRIC correction_list_25k entries=%d rules=%d baseline_avg_ms=%.3f with_proposed_avg_ms=%.3f delta_ms=%.3f proposed_total=%d",
		totalEntries, len(rules), float64(baseAvg.Microseconds())/1000, float64(fullAvg.Microseconds())/1000,
		float64((fullAvg-baseAvg).Microseconds())/1000, last.ProposedRulesTotal)
}

func TestCorrectionListProposedOwnerRulesSkipsResolvedDispositionSuggestions(t *testing.T) {
	discardTarget := dispRule("lr-discarded-target", ledger.StatusActive)
	routeTarget := dispRule("lr-routed-target", ledger.StatusActive)
	openTarget := dispRule("lr-open-target", ledger.StatusActive)

	eDiscarded := proposedTestEntry("e-res-discarded",
		verifiedOwnerEv("2026-12-01", "chats/synth-a", "Verify synthetic checksum before release"),
		verifiedOwnerEv("2026-12-02", "chats/synth-b", "Check synthetic checksum before release"),
	)
	eDiscarded.MapSuggestion = &entry.LedgerMapSuggestion{Action: "attach", RuleID: discardTarget.ID, Day: "2026-12-28"}
	eDiscarded.Verdicts = []entry.Verdict{{
		Mark: entry.DispositionVerdictMark, By: ledger.ConfirmedBySupervisor, At: "2026-12-28T10:00:00Z",
		Disposition: &entry.DispositionRecord{OpID: "op-1", Action: "discard", PendingDay: "2026-12-28", Reason: "synthetic discard", At: "2026-12-28T10:00:00Z"},
	}}

	eRouted := proposedTestEntry("e-res-routed",
		verifiedOwnerEv("2026-12-03", "chats/synth-c", "Always verify synthetic checksum before upload"),
	)
	eRouted.MapSuggestion = &entry.LedgerMapSuggestion{Action: "attach", RuleID: routeTarget.ID, Day: "2026-12-27"}
	eRouted.Verdicts = []entry.Verdict{{
		Mark: entry.DispositionVerdictMark, By: ledger.ConfirmedBySupervisor, At: "2026-12-27T10:00:00Z",
		Disposition: &entry.DispositionRecord{OpID: "op-2", Action: "route", Destination: "project", Target: "synthetic", Landed: "updated page", PendingDay: "2026-12-27", At: "2026-12-27T10:00:00Z"},
	}}

	eOpen := proposedTestEntry("e-res-open",
		verifiedOwnerEv("2026-12-04", "chats/synth-d", "Do not skip synthetic checksum verification"),
	)
	eOpen.MapSuggestion = &entry.LedgerMapSuggestion{Action: "attach", RuleID: openTarget.ID, Day: "2026-12-25"}

	rMixed := safeProposedRule("lr-res-mixed", "Verify synthetic checksums before publishing.", eDiscarded.ID, eRouted.ID, eOpen.ID)

	eAllDiscarded := proposedTestEntry("e-all-discarded",
		verifiedOwnerEv("2026-12-01", "chats/synth-a", "Keep synthetic logs compact"),
		verifiedOwnerEv("2026-12-02", "chats/synth-b", "Keep synthetic logs short"),
	)
	eAllDiscarded.MapSuggestion = &entry.LedgerMapSuggestion{Action: "attach", RuleID: discardTarget.ID, Day: "2026-12-28"}
	eAllDiscarded.Verdicts = []entry.Verdict{{
		Mark: entry.DispositionVerdictMark, By: ledger.ConfirmedBySupervisor, At: "2026-12-28T10:00:00Z",
		Disposition: &entry.DispositionRecord{OpID: "op-3", Action: "discard", PendingDay: "2026-12-28", Reason: "synthetic discard", At: "2026-12-28T10:00:00Z"},
	}}

	eAllRouted := proposedTestEntry("e-all-routed",
		verifiedOwnerEv("2026-12-03", "chats/synth-c", "Write brief synthetic logs"),
	)
	eAllRouted.MapSuggestion = &entry.LedgerMapSuggestion{Action: "attach", RuleID: routeTarget.ID, Day: "2026-12-27"}
	eAllRouted.Verdicts = []entry.Verdict{{
		Mark: entry.DispositionVerdictMark, By: ledger.ConfirmedBySupervisor, At: "2026-12-27T10:00:00Z",
		Disposition: &entry.DispositionRecord{OpID: "op-4", Action: "route", Destination: "space", Target: "synthetic", Landed: "updated space", PendingDay: "2026-12-27", At: "2026-12-27T10:00:00Z"},
	}}

	rAllResolved := safeProposedRule("lr-res-all-done", "Keep synthetic build logs concise.", eAllDiscarded.ID, eAllRouted.ID)

	a, _ := newDispositionApp(t, map[string]*entry.Entry{
		eDiscarded.ID:    eDiscarded,
		eRouted.ID:       eRouted,
		eOpen.ID:         eOpen,
		eAllDiscarded.ID: eAllDiscarded,
		eAllRouted.ID:    eAllRouted,
	}, discardTarget, routeTarget, openTarget, rMixed, rAllResolved)

	got, _ := callCorrectionList(t, a, correctionListArgs{State: "pending", Limit: 50})
	if got.ProposedRulesTotal != 2 || len(got.ProposedRules) != 2 {
		t.Fatalf("proposed_rules = %+v, want 2 items", got.ProposedRules)
	}
	byID := map[string]proposedRuleListItem{}
	for _, item := range got.ProposedRules {
		byID[item.RuleID] = item
	}
	mixed := byID[rMixed.ID]
	if mixed.Suggestion == nil || mixed.Suggestion["action"] != "merge" || mixed.Suggestion["rule_id"] != openTarget.ID {
		t.Fatalf("mixed rule suggestion = %#v (reason=%q), want merge into %s", mixed.Suggestion, mixed.SuggestionReason, openTarget.ID)
	}
	allDone := byID[rAllResolved.ID]
	if allDone.Suggestion != nil || allDone.SuggestionReason != "no existing destination suggestion" {
		t.Fatalf("all-resolved rule suggestion = %#v reason=%q, want nil with no existing destination suggestion", allDone.Suggestion, allDone.SuggestionReason)
	}
}
