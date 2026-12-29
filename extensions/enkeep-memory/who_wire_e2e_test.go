package main

import (
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
)

func TestWhoToolExecutorsReachWireHubPage(t *testing.T) {
	memsrc.ClearPagePoolCache()
	t.Cleanup(memsrc.ClearPagePoolCache)
	r := dispRule("rule-who-wire", ledger.StatusHard)
	r.Origin = ledger.OriginUserAuthored
	r.ConfirmedBy = "user"
	r.HardReason = ledger.HardUserConfirmed
	a, st := newDispositionApp(t, map[string]*entry.Entry{}, r)
	if _, err := callDecide(a, dispositionDecision{
		Action: "who", RuleID: r.ID, Executors: []string{"main", "leader"}, ExpectedRevision: dispRev(0),
	}); err != nil {
		t.Fatal(err)
	}
	ls := a.ledgerSnapshot()
	items := ls.ExportResidentWithOptions(st.S, "2026-12-30", ledger.DefaultPolicy(), ledger.ExportOptions{UnifiedLine: true})
	res, _, err := memsrc.HubPageWith(st.S, nil, []memsrc.Extra{{LedgerItems: items}}, memsrc.Params{
		Contribution: memorySourceID, Limit: 100, ResidentBytes: memsrc.ResidentBytes,
		AsOfDay: "2026-12-30", WireApplicability: true, WireHubReincluded: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, ent := range res.Entries {
		if ent.ID != r.ID {
			continue
		}
		if ent.Who == nil || ent.Who.Mode != "limited" {
			t.Fatalf("wire Who=%+v, want limited main/leader", ent.Who)
		}
		slices.Sort(ent.Who.Executors)
		if !reflect.DeepEqual(ent.Who.Executors, []string{"main", "leader"}) {
			t.Fatalf("wire Who=%+v, want limited main/leader", ent.Who)
		}
		return
	}
	t.Fatalf("rule %s missing from wire HubPageWith entries", r.ID)
}
