package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const dispositionLedgerID = "enkeep-correction-ledger"

var afterDispositionLedgerCommit func() error

func schemaFromJSON(raw string) map[string]any {
	var out map[string]any
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

func correctionListSchema() map[string]any {
	return schemaFromJSON(`{"type":"object","properties":{"state":{"type":"string","enum":["pending","decided"],"default":"pending"},"limit":{"type":"integer","minimum":1,"maximum":100,"default":50},"offset":{"type":"integer","minimum":0,"default":0},"rule_ids":{"type":"array","maxItems":100,"items":{"type":"string"}}}}`)
}

func correctionDecideSchema() map[string]any {
	return schemaFromJSON(`{"type":"object","required":["ledger_id"],"properties":{"ledger_id":{"type":"string","enum":["enkeep-correction-ledger"]},"undo_op_id":{"type":"string"},"decisions":{"type":"array","maxItems":50,"items":{"type":"object","properties":{"action":{"type":"string","enum":["harden","catalog","rewrite","merge","route","discard","who","demote"]},"rule_id":{"type":"string"},"keep_id":{"type":"string"},"drop_ids":{"type":"array","items":{"type":"string"}},"correction_ids":{"type":"array","maxItems":50,"items":{"type":"string"}},"text":{"type":"string"},"expected_revision":{"type":"integer","minimum":0},"expected_revisions":{"type":"object","additionalProperties":{"type":"integer","minimum":0}},"destination":{"type":"string","enum":["space","project","knowledge_base"]},"target":{"type":"string"},"landed":{"type":"string"},"reason":{"type":"string"},"repeat":{"type":"boolean"},"executors":{"type":"array","items":{"type":"string","enum":["main","leader","worker","background"]}}}}}}}`)
}

type correctionListArgs struct {
	State   string   `json:"state"`
	Limit   int      `json:"limit"`
	Offset  int      `json:"offset"`
	RuleIDs []string `json:"rule_ids"`
}

type dispositionDecision struct {
	Action            string            `json:"action"`
	RuleID            string            `json:"rule_id"`
	KeepID            string            `json:"keep_id"`
	DropIDs           []string          `json:"drop_ids"`
	CorrectionIDs     []string          `json:"correction_ids"`
	Text              string            `json:"text"`
	ExpectedRevision  *uint64           `json:"expected_revision"`
	ExpectedRevisions map[string]uint64 `json:"expected_revisions"`
	Destination       string            `json:"destination,omitempty"`
	Target            string            `json:"target,omitempty"`
	Landed            string            `json:"landed,omitempty"`
	Reason            string            `json:"reason"`
	Repeat            bool              `json:"repeat"`
	Executors         []string          `json:"executors"`
	verified          map[string]entry.Evidence
}

type dispositionArgs struct {
	LedgerID  string                `json:"ledger_id"`
	UndoOpID  string                `json:"undo_op_id"`
	Decisions []dispositionDecision `json:"decisions"`
}

type managedLedgerGrant struct {
	Type       string `json:"type"`
	Resource   string `json:"resource"`
	Operation  string `json:"operation"`
	EntryCount int    `json:"entry_count"`
}

func checkManagedLedgerGrant(raw json.RawMessage, in dispositionArgs, turnSource string, grant *managedLedgerGrant) error {
	if grant != nil {
		op, count := "write", len(in.Decisions)
		if in.UndoOpID != "" {
			op, count = "undo", 1
		}
		if grant.Type != "local_revocable" || grant.Resource != in.LedgerID || grant.Operation != op || grant.EntryCount != count {
			return errors.New("managed_ledger grant does not match request")
		}
	}
	if (grant == nil && turnSource != "scheduled") || len(in.Decisions) == 0 {
		return nil
	}
	var body struct {
		Decisions []map[string]json.RawMessage `json:"decisions"`
	}
	if err := json.Unmarshal(raw, &body); err != nil || len(body.Decisions) != len(in.Decisions) {
		return errors.New("invalid decisions payload")
	}
	for i, d := range in.Decisions {
		bad := d.Action == "route" || d.Destination != "" || d.Landed != "" || d.Target != ""
		for k := range body.Decisions[i] {
			bad = bad || strings.EqualFold(k, "destination") || strings.EqualFold(k, "landed") || strings.EqualFold(k, "target")
		}
		if bad {
			return errors.New("managed or scheduled enkeep_correction_decide cannot route or set destination, landed, or target")
		}
	}
	return nil
}

func parseDispositionCall(raw json.RawMessage, roles []string, turnSource string, grant *managedLedgerGrant) (dispositionArgs, error) {
	var in dispositionArgs
	if err := strictDecode(raw, &in); err != nil {
		return in, err
	}
	if !slices.Contains(roles, "main") && !slices.Contains(roles, "leader") {
		return in, errors.New("enkeep_correction_decide requires hub-verified main or leader role")
	}
	if in.LedgerID != dispositionLedgerID {
		return in, fmt.Errorf("ledger_id must be %q", dispositionLedgerID)
	}
	if (in.UndoOpID == "") == (len(in.Decisions) == 0) {
		return in, errors.New("pass either undo_op_id or decisions")
	}
	return in, checkManagedLedgerGrant(raw, in, turnSource, grant)
}

func dispositionBatchHash(ds []dispositionDecision) string {
	b, _ := json.Marshal(ds)
	sum := sha256.Sum256(b)
	return fmt.Sprintf("%x", sum[:])
}

func matchActiveDisposition(ls *ledger.State, st *store.State, ds []dispositionDecision) (prev ledger.RetirementOperation, missing []string, ok bool) {
	prev, ok = ls.FindActiveDispositionByHash(dispositionBatchHash(ds))
	if !ok {
		return prev, nil, false
	}
	anyPending := false
	for _, cid := range allCorrectionIDs(ds) {
		if st == nil || st.Entries[cid] == nil || !slices.ContainsFunc(st.Entries[cid].Verdicts, func(v entry.Verdict) bool { return v.Disposition != nil && v.Disposition.OpID == prev.ID }) {
			missing = append(missing, cid)
		} else if entry.IsPendingDisposition(st.Entries[cid]) {
			anyPending = true
		}
	}
	return prev, missing, len(missing) > 0 || !anyPending
}

func correctionEntryID(id string) string { return stripMemoryIDPrefix(strings.TrimSpace(id)) }

func (a *app) dispositionSnapshot() *store.State {
	base := a.c.St.S
	if snap := a.c.Live.Snapshot(); snap != nil && snap.State != nil {
		base = snap.State
	}
	st, _, _ := a.c.EffectiveState(base)
	return st
}

func ruleForCorrection(ls *ledger.State, e *entry.Entry) *ledger.LedgerRule {
	if ls == nil || e == nil {
		return nil
	}
	if r := ls.Resolve(e.LedgerRef); r != nil && r.Status != ledger.StatusRetired && r.MergedInto == "" {
		return r
	}
	best := ""
	for _, r := range ls.Rules {
		matched := false
		for _, evidenceID := range r.EvidenceIDs {
			if evidenceID == e.ID || ledger.BaseEntryID(evidenceID) == e.ID {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		if cur := ls.Resolve(r.ID); cur != nil && cur.Status != ledger.StatusRetired && cur.MergedInto == "" {
			if best == "" || cur.ID < best {
				best = cur.ID
			}
		}
	}
	if best == "" {
		return nil
	}
	return ls.Rules[best]
}

func originalCorrectionQuote(st *store.State, e *entry.Entry, day string) (entry.Evidence, string, bool) {
	for _, ev := range st.EntryEvidence(e) {
		if day != "" && !strings.HasPrefix(ev.Day, day) {
			continue
		}
		q := strings.TrimSpace(st.QuoteOf(ev))
		if q != "" && entry.IsVerifiedOwnerEvidenceResolved(ev, st.QuoteHint(ev.Ref), q, true) {
			return ev, q, true
		}
	}
	return entry.Evidence{}, "", false
}

func dispositionJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

func correctionDailySuggestion(e *entry.Entry, ls *ledger.State) (map[string]any, string) {
	if e == nil {
		return nil, "daily mapping has not processed this correction yet"
	}
	sug := e.MapSuggestion
	pendingDay := entry.FastHotDay(e)
	fresh := sug != nil && sug.Day != "" && sug.Day >= pendingDay
	if !fresh {
		if d := e.LatestDisposition(); d != nil && (d.Action == "discard" || d.Action == "route") && d.PendingDay < pendingDay {
			return nil, fmt.Sprintf("last disposition on %s was %s; the correction was mentioned again later, so its old rule is not suggested", d.PendingDay, d.Action)
		}
	}
	var target *ledger.LedgerRule
	if fresh && sug.Action == "attach" {
		target = ls.Resolve(sug.RuleID)
		if target == nil {
			return nil, "daily mapping referenced a rule that is no longer available"
		}
	} else if !fresh || sug.Action == "new" {
		target = ruleForCorrection(ls, e)
	}
	if target != nil {
		if fresh && sug.Action == "new" && target.Status == ledger.StatusProposed && !target.UserEdited {
			return map[string]any{"action": "new", "rule_id": target.ID}, ""
		}
		if err := dispositionMergeTarget(ls, target.ID); err != nil {
			return nil, err.Error()
		}
		out := map[string]any{"action": "merge", "rule_id": target.ID}
		if fresh && sug.Action == "attach" {
			out["day"] = sug.Day
		}
		return out, ""
	}
	if !fresh {
		return nil, "daily mapping has not processed this correction occurrence yet"
	}
	switch sug.Action {
	case "skip":
		// map.md uses skip for one-off shells, env runbooks and non-constraining
		// observations alike; it is not proof that the line is not a requirement.
		return nil, "daily mapping skipped this entry; skip is not a judgment that it is not a requirement"
	case "new":
		if err := checkNewCorrectionRule(ls, e); err != nil {
			return nil, err.Error()
		}
		out := map[string]any{"action": "new", "day": sug.Day}
		if scope := strings.TrimSpace(sug.Scope); scope != "" && scope != "global" {
			out["scope"] = scope
		}
		return out, ""
	default:
		return nil, "daily mapping produced no usable destination suggestion"
	}
}

func addProposedRuleSuggestion(item map[string]any, backing []*entry.Entry, ls *ledger.State) {
	var best map[string]any
	bestDay, reason := "", "no existing destination suggestion"
	for _, e := range backing {
		if e != nil && e.Live() && e.ResolvedDisposition() == nil && e.MapSuggestion != nil && e.MapSuggestion.Day != "" {
			if sug, why := correctionDailySuggestion(e, ls); sug != nil && (best == nil || e.MapSuggestion.Day > bestDay) {
				best, bestDay = sug, e.MapSuggestion.Day
			} else if best == nil && why != "" {
				reason = why
			}
		}
	}
	if item["suggestion"] = best; best == nil {
		item["suggestion_reason"] = reason
	}
}

func (a *app) correctionListTool(raw json.RawMessage) (string, error) {
	var in correctionListArgs
	if err := strictDecode(raw, &in); err != nil {
		return "", err
	}
	if in.State == "" {
		in.State = "pending"
	}
	if in.State != "pending" && in.State != "decided" {
		return "", errors.New("state must be pending or decided")
	}
	if in.Limit == 0 {
		in.Limit = 50
	}
	if in.Limit < 1 || in.Limit > 100 {
		return "", errors.New("limit must be 1..100")
	}
	if in.Offset < 0 {
		return "", errors.New("offset must be nonnegative")
	}
	st, ls := a.dispositionSnapshot(), a.ledgerSnapshot()
	if len(in.RuleIDs) > 0 {
		if ls == nil {
			return "", errors.New("ledger unavailable")
		}
		var rules []map[string]any
		for _, id := range in.RuleIDs {
			r := ls.Rules[correctionEntryID(id)]
			if r != nil {
				item := map[string]any{"id": r.ID, "text": r.Text, "compact_text": r.CompactText,
					"status": r.Status, "confirmed_by": r.ConfirmedBy, "confirmed_at": r.ConfirmedAt,
					"hard_reason": r.HardReason, "revision": r.Revision, "user_edited": r.UserEdited,
					"user_confirmed_text": r.UserConfirmedText, "scope": r.Scope}
				if len(r.Executors) > 0 {
					item["who"] = map[string]any{"mode": "limited", "executors": slices.Clone(r.Executors)}
				}
				rules = append(rules, item)
			}
		}
		total := len(rules)
		if in.Offset >= len(rules) {
			rules = nil
		} else {
			rules = rules[in.Offset:]
		}
		if len(rules) > in.Limit {
			rules = rules[:in.Limit]
		}
		return dispositionJSON(map[string]any{"total": total, "count": len(rules), "rules": rules})
	}
	var ids []string
	for id, e := range st.Entries {
		if e == nil {
			continue
		}
		d := e.ResolvedDisposition()
		if in.State == "pending" && !entry.IsPendingDisposition(e) {
			continue
		}
		if in.State == "decided" && d == nil {
			continue
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	total, out := len(ids), []map[string]any{}
	if in.Offset >= len(ids) {
		ids = nil
	} else {
		ids = ids[in.Offset:]
	}
	for _, id := range ids {
		if len(out) == in.Limit {
			break
		}
		e := st.Entries[id]
		item := map[string]any{"correction_id": id, "day": entry.FastHotDay(e), "updated": e.Updated}
		if r := ruleForCorrection(ls, e); r != nil {
			item["rule_id"], item["revision"] = r.ID, r.Revision
		}
		if _, q, ok := originalCorrectionQuote(st, e, ""); ok {
			item["original_quote"] = q
		} else {
			item["quote_unavailable"] = true
		}
		if day, err := time.Parse("2006-01-02", entry.FastHotDay(e)); err == nil {
			item["age_days"] = int(a.localNow().Sub(day).Hours() / 24)
		}
		if d := e.ResolvedDisposition(); d != nil {
			item["day"] = d.PendingDay
			item["decided_at"], item["op_id"], item["action"] = d.At, d.OpID, d.Action
			item["destination"], item["target"], item["reason"], item["landed"] = d.Destination, d.Target, d.Reason, d.Landed
		} else if suggestion, reason := correctionDailySuggestion(e, ls); suggestion != nil {
			item["suggestion"] = suggestion
		} else {
			item["suggestion"] = nil
			item["suggestion_reason"] = reason
		}
		out = append(out, item)
	}
	res := map[string]any{"state": in.State, "total": total, "count": len(out), "items": out}
	if in.State == "pending" {
		proposed, page := ls.ProposedOwnerRules(st, 3, a.sharedRejectedLineages()), []map[string]any{}
		start := min(in.Offset, len(proposed))
		for _, pr := range proposed[start : start+min(in.Limit, len(proposed)-start)] {
			item := map[string]any{"rule_id": pr.Rule.ID, "revision": pr.Rule.Revision, "text": pr.Rule.EffectiveText(), "owner_days": pr.OwnerDays, "latest_owner_day": pr.LatestOwnerDay}
			addProposedRuleSuggestion(item, pr.Backing, ls)
			page = append(page, item)
		}
		res["proposed_rules_total"], res["proposed_rules_count"], res["proposed_rules"] = len(proposed), len(page), page
	}
	return dispositionJSON(res)
}

func checkRevision(d dispositionDecision, r *ledger.LedgerRule) error {
	if d.ExpectedRevision == nil || *d.ExpectedRevision != r.Revision {
		return fmt.Errorf("rule %s expected_revision missing or stale", r.ID)
	}
	return nil
}

func dispositionNamedRule(ls *ledger.State, id string) (*ledger.LedgerRule, error) {
	r := ls.Rules[id]
	if r == nil || r.ID != id || r.MergedInto != "" || r.Status == ledger.StatusRetired {
		return nil, fmt.Errorf("rule %s not found, retired, or is an alias", id)
	}
	return r, nil
}

func dispositionRuleWritable(r *ledger.LedgerRule, action string) error {
	if r.UserEdited {
		return fmt.Errorf("rule %s was personally edited by the user", r.ID)
	}
	if r.Status != ledger.StatusActive && r.Status != ledger.StatusHard {
		return fmt.Errorf("rule %s is %s; it must be active or hard before %s; use catalog or harden first", r.ID, r.Status, action)
	}
	return nil
}

func dispositionMergeTarget(ls *ledger.State, id string) error {
	r, err := dispositionNamedRule(ls, id)
	if err != nil {
		return err
	}
	return dispositionRuleWritable(r, "merge")
}

func checkNewCorrectionRule(ls *ledger.State, e *entry.Entry) error {
	if e.LedgerRef != "" && ls.Resolve(e.LedgerRef) != nil {
		return fmt.Errorf("correction %s already belongs to rule %s; retry with rule_id", e.ID, e.LedgerRef)
	}
	if r := ruleForCorrection(ls, e); r != nil {
		return fmt.Errorf("correction %s already belongs to rule %s; retry with rule_id", e.ID, r.ID)
	}
	return nil
}

func (a *app) undrainedCorrectionEvent(st *store.State, ids []string) error {
	snap := a.c.St.LiveDelta().Snapshot()
	if st == nil || len(ids) == 0 || snap == nil {
		return nil
	}
	for _, ev := range snap.Events {
		if st.AppliedLiveDelta[ev.EventID] != "" {
			continue
		}
		rawIDs := slices.Concat(ev.TargetIDs, ev.EvidenceIDs)
		if ev.Entry != nil {
			rawIDs = append(rawIDs, ev.Entry.ID)
		}
		for _, raw := range rawIDs {
			for _, rawID := range ids {
				if ledger.BaseEntryID(correctionEntryID(raw)) == correctionEntryID(rawID) {
					return fmt.Errorf("correction %s is not persisted yet; retry shortly", correctionEntryID(rawID))
				}
			}
		}
	}
	return nil
}

func (a *app) validateDispositions(ls *ledger.State, st *store.State, ds []dispositionDecision) error {
	if err := a.undrainedCorrectionEvent(st, allCorrectionIDs(ds)); err != nil {
		return err
	}
	if len(ds) == 0 || len(ds) > 50 {
		return errors.New("decisions: 1..50 required")
	}
	seenCorrections := map[string]bool{}
	seenRules := map[string]bool{}
	for i := range ds {
		d := ds[i]
		if len([]rune(strings.TrimSpace(d.Reason))) > 300 {
			return errors.New("reason must be at most 300 characters")
		}
		if d.Repeat && len(d.CorrectionIDs) == 0 {
			return errors.New("repeat requires correction_ids in the same decision")
		}
		for _, cid := range d.CorrectionIDs {
			cid = correctionEntryID(cid)
			if seenCorrections[cid] {
				return fmt.Errorf("correction %s appears in more than one decision", cid)
			}
			seenCorrections[cid] = true
			if e := st.Entries[cid]; e == nil || !e.Live() {
				return fmt.Errorf("correction %s not found or not live", cid)
			} else if d.Repeat {
				day := correctionPendingDay(e)
				if day == "" {
					return fmt.Errorf("repeat requires an occurrence day for correction %s", cid)
				}
				if ev, _, ok := originalCorrectionQuote(st, e, day); !ok {
					return fmt.Errorf("repeat requires a verified owner quote on %s for correction %s", day, cid)
				} else {
					if d.verified == nil {
						d.verified = map[string]entry.Evidence{}
						ds[i].verified = d.verified
					}
					d.verified[cid] = ev
				}
			}
		}
		rid := d.RuleID
		if d.Action == "merge" {
			rid = d.KeepID
		}
		if d.Action != "merge" && len(d.DropIDs) > 0 {
			return errors.New("drop_ids are only allowed for merge")
		}
		if d.Action == "route" && rid == "" && len(d.CorrectionIDs) == 0 {
			return errors.New("route requires rule_id or correction_ids")
		}
		if rid != "" {
			r, err := dispositionNamedRule(ls, rid)
			if err != nil {
				return err
			}
			if d.Action == "merge" || d.Action == "rewrite" || d.Action == "who" || d.Action == "demote" {
				if err := dispositionRuleWritable(r, d.Action); err != nil {
					return err
				}
			} else if r.UserEdited {
				return fmt.Errorf("rule %s was personally edited by the user", r.ID)
			}
			if d.Action != "merge" {
				if err := checkRevision(d, r); err != nil {
					return err
				}
			}
		}
		switch d.Action {
		case "harden", "catalog":
			if rid == "" {
				if len(d.CorrectionIDs) == 0 || strings.TrimSpace(d.Text) == "" {
					return fmt.Errorf("%s without rule_id requires correction_ids and text", d.Action)
				}
				for _, cid := range d.CorrectionIDs {
					e := st.Entries[correctionEntryID(cid)]
					if err := checkNewCorrectionRule(ls, e); err != nil {
						return err
					}
				}
			}
			if d.Action == "catalog" && strings.TrimSpace(d.Text) == "" {
				return errors.New("catalog requires text")
			}
		case "rewrite":
			if rid == "" || strings.TrimSpace(d.Text) == "" {
				return errors.New("rewrite requires rule_id and text")
			}
		case "merge":
			if d.KeepID == "" || (len(d.DropIDs) == 0 && len(d.CorrectionIDs) == 0) {
				return errors.New("merge requires keep_id and drop_ids or correction_ids")
			}
			for _, id := range append(slices.Clone(d.DropIDs), d.KeepID) {
				r, err := dispositionNamedRule(ls, id)
				if err != nil || (r.UserEdited && id == d.KeepID) {
					return fmt.Errorf("merge target %s missing, retired, aliased, or user-edited", id)
				}
				if rev, ok := d.ExpectedRevisions[r.ID]; !ok || rev != r.Revision {
					return fmt.Errorf("merge %s expected_revisions missing or stale", r.ID)
				}
			}
		case "route":
			if d.Destination != "space" && d.Destination != "project" && d.Destination != "knowledge_base" {
				return errors.New("route destination must be space, project or knowledge_base")
			}
			if strings.TrimSpace(d.Target) == "" {
				return errors.New("route target is required")
			}
			if n := len([]rune(strings.TrimSpace(d.Landed))); n < 1 || n > 300 {
				return errors.New("route landed is required and must be 1..300 characters")
			}
		case "discard":
			if d.Repeat {
				return errors.New("discard cannot be marked repeat; use merge, catalog, harden, or route")
			}
			if d.RuleID != "" {
				return errors.New("discard registers only the correction and cannot target a rule_id")
			}
			if len(d.CorrectionIDs) == 0 || strings.TrimSpace(d.Reason) == "" {
				return errors.New("discard requires correction_ids and reason")
			}
		case "who":
			if rid == "" || len(d.Executors) == 0 || len(d.Executors) > 4 {
				return errors.New("who requires rule_id and 1..4 executors")
			}
			if len(d.CorrectionIDs) > 0 {
				return errors.New("who cannot target correction_ids")
			}
			seenRoles := map[string]bool{}
			for _, role := range d.Executors {
				switch role {
				case "main", "leader", "worker", "background":
				default:
					return fmt.Errorf("unknown executor %q", role)
				}
				if seenRoles[role] {
					return fmt.Errorf("duplicate executor %q", role)
				}
				seenRoles[role] = true
			}
		case "demote":
			if rid == "" || strings.TrimSpace(d.Reason) == "" || len(d.CorrectionIDs) > 0 {
				return errors.New("demote requires rule_id and reason without correction_ids")
			}
		default:
			return fmt.Errorf("unknown action %q", d.Action)
		}
		ruleIDs := []string{rid}
		if d.Action == "merge" {
			ruleIDs = append(append([]string(nil), d.DropIDs...), d.KeepID)
		}
		localRules := map[string]bool{}
		for _, id := range ruleIDs {
			if id == "" || localRules[id] {
				continue
			}
			if seenRules[id] {
				return fmt.Errorf("rule %s appears in more than one action", id)
			}
			localRules[id] = true
			seenRules[id] = true
		}
	}
	return nil
}

func allCorrectionIDs(ds []dispositionDecision) []string {
	seen := map[string]bool{}
	var out []string
	for _, d := range ds {
		for _, id := range d.CorrectionIDs {
			id = correctionEntryID(id)
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	sort.Strings(out)
	return out
}

func attachCorrectionsToTarget(ls *ledger.State, st *store.State, r *ledger.LedgerRule, d dispositionDecision, day string) error {
	drops := map[string]bool{}
	for _, id := range d.DropIDs {
		drops[id] = true
	}
	for _, cid := range d.CorrectionIDs {
		e := st.Entries[correctionEntryID(cid)]
		linked := ruleForCorrection(ls, e)
		if linked != nil && linked.ID != r.ID && !drops[linked.ID] {
			return fmt.Errorf("correction %s belongs to other rule %s; name it in drop_ids or retry without correction_ids", e.ID, linked.ID)
		}
		if d.Repeat {
			q := d.verified[correctionEntryID(cid)]
			ledger.AccountEvidenceToRuleWithPolicy(ls, st, e, q, strings.TrimSpace(st.QuoteOf(q)), ledger.RelViolation, day, r.ID)
		} else if linked == nil {
			ledger.AccountEntryToRuleWithPolicy(ls, st, e, "reinforce", day, ledger.DefaultPolicy(), r.ID)
		}
	}
	return nil
}

func correctionPendingDay(e *entry.Entry) string {
	if d := entry.FastHotDay(e); d != "" {
		return d
	}
	for _, value := range []string{e.Last, e.Updated} {
		if len(value) >= 10 {
			return value[:10]
		}
	}
	return ""
}

func (a *app) registerDispositions(opID, at string, ds []dispositionDecision, links map[string]string, targets []string) error {
	for _, id := range targets {
		if a.c.St.S.Entries[id] == nil {
			return fmt.Errorf("ledger op %s committed but correction %s is unavailable", opID, id)
		}
	}
	for _, d := range ds {
		for _, cid := range d.CorrectionIDs {
			if id := correctionEntryID(cid); slices.Contains(targets, id) {
				e := a.c.St.MutateEntry(id)
				rec := &entry.DispositionRecord{OpID: opID, Action: d.Action, Destination: d.Destination, Target: d.Target,
					Reason: strings.TrimSpace(d.Reason), Landed: strings.TrimSpace(d.Landed), PendingDay: correctionPendingDay(e), Repeat: d.Repeat, At: at}
				if target := links[e.ID]; target != "" {
					e.LedgerRef = target
				}
				e.Flags = slices.DeleteFunc(e.Flags, func(f string) bool { return strings.HasPrefix(f, entry.FlagFastHot) })
				e.Verdicts = append(e.Verdicts, entry.Verdict{Mark: entry.DispositionVerdictMark, By: ledger.ConfirmedBySupervisor, At: at, Note: rec.Reason, Disposition: rec})
			}
		}
	}
	if err := a.c.St.SaveReleasingLock(); err != nil {
		return fmt.Errorf("ledger op %s committed; correction registration not saved: %w", opID, err)
	}
	a.c.Publish()
	a.invalidateMemoryCaches("supervisor_disposition")
	return nil
}

func (a *app) dispositionWriteTool(ctx context.Context, raw json.RawMessage, callerRoles []string, turnSource string, grant *managedLedgerGrant) (string, error) {
	in, err := parseDispositionCall(raw, callerRoles, turnSource, grant)
	if err != nil {
		return "", err
	}
	h := a.ledgerHolder()
	if h == nil {
		return "", errors.New("ledger unavailable")
	}
	h.LockOps()
	defer h.UnlockOps()
	unlock, ok := a.c.TryLockPrimary()
	if !ok {
		return "", errors.New("a memory pass is running; retry")
	}
	defer unlock()
	if err := h.Reload(); err != nil {
		return "", err
	}
	if in.UndoOpID != "" {
		return a.undoDispositionLocked(h, in.UndoOpID)
	}
	st, batchHash := a.c.St.S, dispositionBatchHash(in.Decisions)
	if prev, missing, ok := matchActiveDisposition(h.Snapshot(), st, in.Decisions); ok {
		if len(missing) == 0 {
			return dispositionJSON(map[string]any{"ok": true, "op_id": prev.ID, "duplicate": true, "message": "batch already applied"})
		}
		if err := a.undrainedCorrectionEvent(st, missing); err != nil {
			return "", err
		}
		if err := a.registerDispositions(prev.ID, prev.At, in.Decisions, prev.Disposition.LedgerRefWrites, missing); err != nil {
			return "", err
		}
		return dispositionJSON(map[string]any{"ok": true, "op_id": prev.ID, "completed": true, "registered": len(missing), "message": "completed missing correction registration for existing batch"})
	}
	if err := a.validateDispositions(h.Snapshot(), st, in.Decisions); err != nil {
		return "", err
	}
	before, cids := h.Snapshot().Clone(), allCorrectionIDs(in.Decisions)
	originalRefs := map[string]string{}
	for _, id := range cids {
		if e := st.Entries[id]; e != nil {
			originalRefs[id] = e.LedgerRef
		}
	}
	now, day := a.localNow().Format(time.RFC3339Nano), a.localDay()
	op := ledger.RetirementOperation{ID: ledger.NewLocalRetirementOpID(before.RetirementOpSeq), At: now}
	results := []map[string]any{}
	links := map[string]string{}
	if err = h.Update(func(ls *ledger.State) (bool, error) {
		for _, d := range in.Decisions {
			rid := d.RuleID
			if d.Action == "merge" {
				rid = d.KeepID
			}
			if rid == "" && d.Action == "route" {
				results = append(results, map[string]any{"action": d.Action, "registered": len(d.CorrectionIDs)})
				continue
			}
			if rid == "" && d.Action == "discard" {
				continue
			}
			r := ls.Resolve(rid)
			if rid == "" {
				cid := correctionEntryID(d.CorrectionIDs[0])
				var res ledger.AccountResult
				if d.Repeat {
					q := d.verified[cid]
					res = ledger.AccountEvidenceToRuleWithPolicy(ls, st, st.Entries[cid], q, strings.TrimSpace(st.QuoteOf(q)), ledger.RelViolation, day, "")
				} else {
					res = ledger.AccountEntryToRuleWithPolicy(ls, st, st.Entries[cid], "reinforce", day, ledger.DefaultPolicy(), "")
				}
				if res.RuleID == "" || !res.Created {
					return false, fmt.Errorf("correction matched existing rule %s; retry with rule_id", res.RuleID)
				}
				rid, r = res.RuleID, ls.Resolve(res.RuleID)
			}
			if r == nil {
				return false, errors.New("rule disappeared during batch")
			}
			if d.Action == "merge" || d.Action == "harden" || d.Action == "catalog" || d.Action == "rewrite" || d.Action == "route" {
				if err := attachCorrectionsToTarget(ls, st, r, d, day); err != nil {
					return false, err
				}
			}
			if d.Action == "merge" {
				var report string
				if err := ls.MergeRules(r.ID, d.DropIDs, d.Text, "", "", nil, day, ledger.MergeOptions{Actor: ledger.ConfirmedBySupervisor, NamedHard: true, Report: &report}); err != nil {
					return false, err
				}
				for _, did := range d.DropIDs {
					dr := ls.Rules[did]
					if dr == nil || dr.Status != ledger.StatusRetired || dr.MergedInto != r.ID {
						if report != "" {
							return false, fmt.Errorf("merge did not retire %s into %s: %s", did, r.ID, report)
						}
						return false, fmt.Errorf("merge did not retire %s into %s", did, r.ID)
					}
				}
			} else if d.Action == "rewrite" {
				if !ls.EditRuleText(r.ID, d.Text, day, ledger.ConfirmedBySupervisor) {
					return false, errors.New("rewrite failed")
				}
			} else if d.Action == "harden" || d.Action == "catalog" {
				if strings.TrimSpace(d.Text) != "" && !ls.EditRuleText(r.ID, d.Text, day, ledger.ConfirmedBySupervisor) {
					return false, errors.New("wording update failed")
				}
				if !ls.ConfirmRule(r.ID, ledger.ConfirmedBySupervisor, day, d.Action == "harden") {
					return false, errors.New("confirmation failed")
				}
			} else if d.Action == "route" {
				scope := d.Destination + ":" + strings.TrimSpace(d.Target)
				if !ls.RouteRule(r.ID, scope, day) {
					return false, errors.New("route failed")
				}
			} else if d.Action == "who" {
				r.Executors = slices.Clone(d.Executors)
				sort.Strings(r.Executors)
				r.Revision++
			} else if d.Action == "demote" && !ls.DemoteRule(r.ID, day) {
				return false, errors.New("demote failed")
			}
			r = ls.Resolve(r.ID)
			previous := before.Resolve(r.ID)
			if previous != nil && r.Revision <= previous.Revision {
				r.Revision = previous.Revision + 1
			}
			if rid != "" {
				r.SupervisorDecidedAt = now
			}
			for _, cid := range d.CorrectionIDs {
				links[correctionEntryID(cid)] = r.ID
			}
			results = append(results, map[string]any{"action": d.Action, "rule_id": r.ID, "revision": r.Revision, "confirmed_by": r.ConfirmedBy,
				"violations": ledger.EffectiveViolationCount(r), "recent_violations_14d": r.RecentViol14d, "status": r.Status,
				"hard_before": previous != nil && previous.Status == ledger.StatusHard, "hard_after": r.Status == ledger.StatusHard})
		}
		op.TargetRuleID = resultsFirstRule(results)
		op.Disposition = &ledger.DispositionState{BatchHash: batchHash, LedgerRefs: originalRefs, LedgerRefWrites: links}
		return true, ls.FinishDisposition(&op, before, cids)
	}); err != nil {
		return "", err
	}
	if afterDispositionLedgerCommit != nil {
		if err := afterDispositionLedgerCommit(); err != nil {
			return "", fmt.Errorf("ledger op %s committed but correction registration did not run: %w", op.ID, err)
		}
	}
	if err := a.registerDispositions(op.ID, now, in.Decisions, links, cids); err != nil {
		return "", err
	}
	return dispositionJSON(map[string]any{"ok": true, "op_id": op.ID, "results": results})
}

func resultsFirstRule(results []map[string]any) string {
	for _, r := range results {
		if id, _ := r["rule_id"].(string); id != "" {
			return id
		}
	}
	return ""
}

func (a *app) undoDispositionLocked(h *ledger.Holder, id string) (string, error) {
	op, ok := h.Snapshot().DispositionOperation(id)
	if !ok {
		return "", h.Snapshot().DispositionMissingError(id)
	}
	if err := a.undrainedCorrectionEvent(a.c.St.S, op.Disposition.CorrectionIDs); err != nil {
		return "", err
	}
	if op.UndoneAt == "" {
		for _, cid := range op.Disposition.CorrectionIDs {
			if a.c.St.S.Entries[cid] == nil {
				where := "unavailable outside hot memory"
				if _, cold, _ := a.c.St.LookupColdOnly(cid); cold {
					where = "in cold storage"
				}
				return "", fmt.Errorf("correction %s is %s; undo stopped before ledger changes", cid, where)
			}
		}
		st := a.c.St.S
		if err := h.Update(func(ls *ledger.State) (bool, error) {
			_, err := ls.UndoDisposition(id, a.localNow().Format(time.RFC3339Nano), st)
			return err == nil, err
		}); err != nil {
			return "", err
		}
		op, _ = h.Snapshot().DispositionOperation(id)
	}
	for _, cid := range op.Disposition.CorrectionIDs {
		e := a.c.St.MutateEntry(cid)
		if e == nil {
			continue
		}
		pendingDay := ""
		hadFast := entry.FastHotDay(e) != ""
		kept := e.Verdicts[:0]
		for _, v := range e.Verdicts {
			if v.Disposition != nil && v.Disposition.OpID == id {
				pendingDay = v.Disposition.PendingDay
				continue
			}
			kept = append(kept, v)
		}
		e.Verdicts = kept
		e.LedgerRef = ledger.RestoredDispositionRef(op.Disposition, cid, e.LedgerRef)
		if !hadFast && pendingDay != "" {
			entry.SetFastHot(e, pendingDay)
		}
	}
	if err := a.c.St.SaveReleasingLock(); err != nil {
		return "", err
	}
	a.c.Publish()
	a.invalidateMemoryCaches("supervisor_disposition_undo")
	return dispositionJSON(map[string]any{"ok": true, "undone": id, "restored_rules": len(op.Disposition.Rules)})
}
