package main

import (
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestR7LongEntryHidesTruncatedEditor(t *testing.T) {
	a := v4App(t)
	a.c.St.Lock()
	a.c.St.S.Entries["e-long-r7"] = &entry.Entry{ID: "e-long-r7", Facet: entry.World, Status: entry.Stable,
		Text: strings.Repeat("长", 2001)}
	a.c.St.Unlock()
	for _, edit := range []bool{false, true} {
		p := page{Tab: tabFacets, Facet: string(entry.World), Open: "e:e-long-r7", Edit: edit}
		v, raw := render(t, a, p, "zh-Hans")
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("edit=%v view exceeds protocol limits: %v", edit, err)
		}
		if hasNamedField(v, "text") || findActionComponent(v, "act:edit:e-long-r7") != nil {
			t.Fatalf("edit=%v exposed a truncated editor or save action", edit)
		}
		if !strings.Contains(raw, "这条太长，不能在这里改；不对可以标「不对」") {
			t.Fatalf("edit=%v misses the plain long-entry explanation", edit)
		}
	}
}

func TestR7LedgerScopesUseHumanLabels(t *testing.T) {
	a := v4App(t)
	a.openLedger(a.c.St.Dir)
	err := a.led.Update(func(ls *ledger.State) (bool, error) {
		for id, scope := range map[string]string{
			"lr-r7-project": "project:orchard-alpha",
			"lr-r7-runtime": "runtime:cli-beta",
			"lr-r7-global":  "global",
		} {
			ls.Rules[id] = &ledger.LedgerRule{ID: id, Kind: ledger.KindRule, Scope: scope,
				Text: "Synthetic rule " + id, Status: ledger.StatusActive}
		}
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{
		"lr-r7-project": "范围 orchard-alpha",
		"lr-r7-runtime": "范围 cli-beta",
		"lr-r7-global":  "范围 所有项目",
	} {
		_, raw := render(t, a, page{Tab: tabStart, Open: "lr:" + id}, "zh-Hans")
		if !strings.Contains(raw, want) || strings.Contains(raw, "project:") || strings.Contains(raw, "runtime:") {
			t.Fatalf("rule %s scope view misses %q or leaks a prefix: %s", id, want, raw)
		}
	}
	_, list := render(t, a, page{Tab: tabStart, Open: "ledger"}, "zh-Hans")
	if !strings.Contains(list, "orchard-alpha") || !strings.Contains(list, "cli-beta") ||
		strings.Contains(list, "project:") || strings.Contains(list, "runtime:") {
		t.Fatalf("ledger list scope labels are wrong: %s", list)
	}
}
