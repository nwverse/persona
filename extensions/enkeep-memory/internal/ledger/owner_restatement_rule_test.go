package ledger

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestReleasedRestatementCreatesRuleWithoutOverwritingRetiredRule(t *testing.T) {
	const text = "Keep deployment notes concise and factual"
	oldID := RuleID(KindRule, "global", text)
	oldText := text
	ls := NewState()
	ls.Rules[oldID] = &LedgerRule{
		ID: oldID, Kind: KindRule, Scope: "global", Text: oldText, CompactText: oldText,
		Status: StatusRetired, Origin: OriginExtracted,
	}
	ts := entry.NewLineageTombstone(oldID, []string{"i-old-rule-entry"}, "2026-12-29T10:00:00Z", "")
	ts.TextFingerprint = text
	ls.RejectedLineages = []entry.LineageTombstone{ts}

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	day := "2026-12-30"
	e := &entry.Entry{
		ID: "i-released-rule-restatement", Facet: entry.Interaction, Grain: entry.Action,
		Type: "rule", Text: text, Status: entry.Candidate, Origin: entry.Behavior,
		First: day, Last: day,
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/owner", Day: day, N: 2,
			Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
			Quote: text + " latest wording",
		}},
	}
	st.S.Entries[e.ID] = e

	res := AccountFromEntryWithPolicy(ls, st.S, e, "reinforce", day, DefaultPolicy())
	if res.Tombstoned || !res.Created || res.RuleID == "" || res.RuleID == oldID {
		t.Fatalf("released restatement result=%+v, want a new rule instead of retired %s", res, oldID)
	}
	old := ls.Rules[oldID]
	if old == nil || old.Status != StatusRetired || old.Text != oldText {
		t.Fatalf("retired rule changed: %+v", old)
	}
	if created := ls.Rules[res.RuleID]; created == nil || created.Text != text {
		t.Fatalf("new rule %s missing or changed wording: %+v", res.RuleID, created)
	}
}
