package main

import (
	"os"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestScopeSaveReloadProbe(t *testing.T) {
	dir := os.Getenv("SCOPE_SNAPSHOT_DIR")
	if dir == "" {
		t.Skip("diagnostic snapshot save probe")
	}
	st, err := store.OpenWithOptions(dir, serveStoreOpenOptions())
	if err != nil {
		t.Fatal(err)
	}
	st.S.ForEachEntryEvidence(nil, func(*entry.Entry, []entry.Evidence) {})
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
}

func TestR3NoopSave(t *testing.T) {
	if os.Getenv("R3_NOOP") == "" {
		t.Skip("diagnostic no-op save")
	}
	st, err := store.Open(os.Getenv("SCOPE_SNAPSHOT_DIR"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
}

func TestScopeReadingProbe(t *testing.T) {
	dir, id := os.Getenv("SCOPE_SNAPSHOT_DIR"), os.Getenv("SCOPE_ENTRY_ID")
	if dir == "" || id == "" {
		t.Skip("diagnostic reading probe")
	}
	st, err := store.OpenWithOptions(dir, serveStoreOpenOptions())
	if err != nil {
		t.Fatal(err)
	}
	lookup := store.EntryLookup(st.S)
	e := lookup(id)
	if e == nil {
		t.Fatalf("entry %s not found", id)
	}
	src := &exitline.ClaimsSource{Mode: "on", Lookup: lookup, HotLookup: store.HotEntryLookup(st.S)}
	res := exitline.ReadingFromEntriesResolved(src, id, []*entry.Entry{e}, settle.ClaimsContext{})
	t.Logf("entry facet=%q class=%q origin=%q user=%v members=%d", e.Facet, e.EffectiveMemoryClass(), e.OriginVersion, e.User != nil, len(e.Members))
	for _, mid := range []string{"j-3a42848559", "j-be9feaddfa", "j-24a066990a"} {
		if me := lookup(mid); me != nil {
			t.Logf("lookup %s facet=%q class=%q origin=%q merged=%q", mid, me.Facet, me.EffectiveMemoryClass(), me.OriginVersion, me.MergedInto)
		} else {
			t.Logf("lookup %s returned nil", mid)
		}
	}
	for _, g := range res.Reading.Groups {
		t.Logf("group=%s facet=%q class=%q origin=%q ledger=%v user=%v place=%s basis=%v",
			g.Group.ID, g.Input.ScopeFacet, g.Input.ScopeMemoryClass, g.Input.ScopeOriginVersion,
			g.Input.ScopeLedger, g.Input.ScopeUserOwned, g.App.Place.Value, g.App.Place.Basis)
	}
}
