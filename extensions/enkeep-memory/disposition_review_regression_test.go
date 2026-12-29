package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
)

func TestDispositionRejectsWrongCorrectionWithoutReviving(t *testing.T) {
	e := dispEntry("entry-a", "2026-12-28")
	e.Verdicts = append(e.Verdicts, entry.Verdict{Mark: "wrong", By: "user"})
	a, _ := newDispositionApp(t, map[string]*entry.Entry{e.ID: e})
	_, err := callDecide(a, dispositionDecision{Action: "discard", CorrectionIDs: []string{e.ID}, Reason: "covered"})
	if err == nil || !strings.Contains(err.Error(), "not live") {
		t.Fatalf("wrong correction error=%v", err)
	}
	if len(a.c.St.S.Entries[e.ID].Verdicts) != 1 {
		t.Fatal("rejected disposition appended a verdict")
	}
}

func TestDispositionRejectsRetiredAliasAndRepeatedRule(t *testing.T) {
	retired := dispRule("rule-retired", ledger.StatusRetired)
	a, _ := newDispositionApp(t, nil, retired)
	_, err := callDecide(a, dispositionDecision{Action: "harden", RuleID: retired.ID, ExpectedRevision: dispRev(0)})
	if err == nil || !strings.Contains(err.Error(), "retired") {
		t.Fatalf("retired rule error=%v", err)
	}

	keep := dispRule("rule-keep", ledger.StatusActive)
	alias := dispRule("rule-alias", ledger.StatusRetired)
	alias.MergedInto = keep.ID
	a, _ = newDispositionApp(t, nil, keep, alias)
	_, err = callDecide(a, dispositionDecision{Action: "rewrite", RuleID: alias.ID, Text: "Synthetic wording", ExpectedRevision: dispRev(0)})
	if err == nil || !strings.Contains(err.Error(), "alias") {
		t.Fatalf("alias error=%v", err)
	}

	a, _ = newDispositionApp(t, nil, keep)
	_, err = callDecide(a,
		dispositionDecision{Action: "harden", RuleID: keep.ID, ExpectedRevision: dispRev(0)},
		dispositionDecision{Action: "rewrite", RuleID: keep.ID, Text: "Synthetic wording", ExpectedRevision: dispRev(0)})
	if err == nil || !strings.Contains(err.Error(), "more than one action") {
		t.Fatalf("repeated rule error=%v", err)
	}
}

func TestDispositionDecidedListOffset(t *testing.T) {
	entries := map[string]*entry.Entry{}
	var ids []string
	for _, id := range []string{"entry-a", "entry-b", "entry-c"} {
		e := dispEntry(id, "2026-12-28")
		entries[id] = e
		ids = append(ids, id)
	}
	a, _ := newDispositionApp(t, entries)
	if _, err := callDecide(a, dispositionDecision{Action: "discard", CorrectionIDs: ids, Reason: "covered"}); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(correctionListArgs{State: "decided", Limit: 2, Offset: 1})
	text, err := a.callTool(context.Background(), "enkeep_correction_list", raw)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Total int `json:"total"`
		Count int `json:"count"`
		Items []struct {
			ID string `json:"correction_id"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	if out.Total != 3 || out.Count != 2 || len(out.Items) != 2 || out.Items[0].ID != "entry-b" || out.Items[1].ID != "entry-c" {
		t.Fatalf("offset page total=%d count=%d items=%+v", out.Total, out.Count, out.Items)
	}
}

func TestDispositionRoutePreservesConfirmedOriginalText(t *testing.T) {
	r := dispRule("rule-r1", ledger.StatusHard)
	r.ConfirmedBy, r.HardReason = "user", ledger.HardUserConfirmed
	original := r.Text
	a, _ := newDispositionApp(t, nil, r)
	_, err := callDecide(a, dispositionDecision{Action: "route", RuleID: r.ID,
		Destination: "project", Target: "synthetic", Landed: "synthetic page written", ExpectedRevision: dispRev(0)})
	if err != nil {
		t.Fatal(err)
	}
	got := a.ledgerSnapshot().Rules[r.ID]
	if got.ConfirmedBy != ledger.ConfirmedBySupervisor || got.UserConfirmedText != original {
		t.Fatalf("route authority=%q original saved=%q", got.ConfirmedBy, got.UserConfirmedText)
	}
}
