package assistant

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/proto"
)

// H1 (schema/extension/memory.schema.json, server/internal/proto/assistant_entries.go): the optional where/who/when
// applicability triple is decoded and validated at the memory source's entry boundary. Entries that omit the blocks
// map and assemble exactly as before; a malformed block or an unknown enum drops only that entry, never the page.

// The four owner-selectable standing tiers (H5), with 32768 the new fourth and the assembler ceiling.
func TestMemoryExtensionStandingOptionsFourTiers(t *testing.T) {
	if want := []int{memoryExtensionStandingDefault, 8192, 16384, 32768}; !slices.Equal(memoryExtensionStandingOptions, want) {
		t.Errorf("standing options = %v, want %v", memoryExtensionStandingOptions, want)
	}
	if memoryExtensionStandingCeiling != 32768 {
		t.Errorf("ceiling = %d, want 32768", memoryExtensionStandingCeiling)
	}
}

// An entry without the applicability blocks decodes to nil blocks, maps to a proto entry with nil blocks and the
// same hardcoded scope the assembler always gave extension entries, and is carried by the assembly unchanged.
func TestMemoryApplicabilityAbsentCompatible(t *testing.T) {
	page := wire.MemoryEntriesResult{Tagged: true, Entries: []wire.MemoryEntry{
		{ID: "qa-plain", Text: "qa: a rule with no applicability blocks", Status: "active", Standing: true},
	}}
	b := memoryExtensionBatchOf([]wire.MemoryEntriesResult{page})
	if len(b.Entries) != 1 {
		t.Fatalf("batch entries = %d, want 1", len(b.Entries))
	}
	e := b.Entries[0]
	if e.Where != nil || e.Who != nil || e.When != nil {
		t.Errorf("absent blocks mapped to %+v / %+v / %+v", e.Where, e.Who, e.When)
	}
	pe := b.assistantEntries()[0]
	if pe.Where != nil || pe.Who != nil || pe.When != nil {
		t.Errorf("proto entry gained blocks: %+v / %+v / %+v", pe.Where, pe.Who, pe.When)
	}
	if pe.Scope.Executor != "any" || !pe.Scope.Personal || pe.Status != proto.AssistantEntryStatusActive {
		t.Errorf("the extension entry's carried scope changed: %+v status %q", pe.Scope, pe.Status)
	}
	f := standingMain
	f.ExtensionStanding = memoryExtensionStandingCeiling
	a := assembleEntries(b.assistantEntries(), f, knownGeneral)
	if got, want := entryIDList(a.Entries), []string{memoryExtensionIDPrefix + "qa-plain"}; !slices.Equal(got, want) {
		t.Errorf("assembly of a block-less entry = %v, want %v", got, want)
	}
}

// A well-formed triple with every collection and both date and event ends maps through to the proto contract with
// its values intact.
func TestMemoryApplicabilityValidTriple(t *testing.T) {
	w := wire.MemoryEntry{
		ID: "qa-triple", Text: "qa: project rule carrying the full applicability triple", Status: "active", Standing: true,
		Where: &wire.MemoryWhere{Mode: "limited",
			Places: []wire.MemoryPlaceRef{
				{Kind: "project", ID: "qa-project-a", Name: "QA Project A"},
				{Kind: "space", ID: "qa-space-main"},
			},
			Excluded: []wire.MemoryPlaceRef{{Kind: "task", ID: "qa-task-once", Name: "QA one-off task"}},
		},
		Who: &wire.MemoryWho{Mode: "limited", Executors: []string{"main", "leader", "worker", "background"}},
		When: &wire.MemoryWhen{Mode: "limited", Start: "2026-01-15",
			End: &wire.MemoryWhenEnd{Date: "2026-12-31"}},
	}
	b := memoryExtensionBatchOf([]wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{w}}})
	if len(b.Entries) != 1 {
		t.Fatalf("valid triple entry dropped: %v", memoryWireIDs(b))
	}
	e := b.Entries[0]
	if e.Where == nil || e.Where.Mode != proto.AssistantEntryApplicabilityLimited || len(e.Where.Places) != 2 ||
		e.Where.Places[0].Kind != proto.AssistantEntryPlaceProject || e.Where.Places[0].ID != "qa-project-a" ||
		e.Where.Places[0].Name != "QA Project A" || e.Where.Places[1].Kind != proto.AssistantEntryPlaceSpace ||
		len(e.Where.Excluded) != 1 || e.Where.Excluded[0].Kind != proto.AssistantEntryPlaceTask {
		t.Errorf("where mapped wrong: %+v", e.Where)
	}
	if e.Who == nil || e.Who.Mode != proto.AssistantEntryApplicabilityLimited ||
		!slices.Equal(e.Who.Executors, []string{"main", "leader", "worker", "background"}) {
		t.Errorf("who mapped wrong: %+v", e.Who)
	}
	if e.When == nil || e.When.Mode != proto.AssistantEntryApplicabilityLimited || e.When.Start != "2026-01-15" ||
		e.When.End == nil || e.When.End.Date != "2026-12-31" {
		t.Errorf("when mapped wrong: %+v", e.When)
	}
	pe := b.assistantEntries()[0]
	if pe.Where != e.Where || pe.Who != e.Who || pe.When != e.When {
		t.Error("assistantEntries did not carry the decoded triple pointers")
	}

	// The event-ended and the two open three-way modes are valid too.
	event := wire.MemoryEntry{ID: "qa-event-end", Text: "qa: ends when the to-do closes", Status: "active",
		When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "qa-todo-1", Label: "QA task done"}}}
	anyWhere := wire.MemoryEntry{ID: "qa-any", Text: "qa: everywhere and long-lived", Status: "active",
		Where: &wire.MemoryWhere{Mode: "any"}, Who: &wire.MemoryWho{Mode: "any"}, When: &wire.MemoryWhen{Mode: "any"}}
	unstated := wire.MemoryEntry{ID: "qa-unstated", Text: "qa: never said how far it reaches", Status: "active",
		Where: &wire.MemoryWhere{Mode: "unstated"}, Who: &wire.MemoryWho{Mode: "unstated"}, When: &wire.MemoryWhen{Mode: "unstated"}}
	b2 := memoryExtensionBatchOf([]wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{event, anyWhere, unstated}}})
	if len(b2.Entries) != 3 {
		t.Fatalf("open-mode/event entries dropped: %v", memoryWireIDs(b2))
	}
	byID := map[string]memoryExtensionEntry{}
	for _, e := range b2.Entries {
		byID[e.ID] = e
	}
	if e := byID["qa-event-end"]; e.When == nil || e.When.End == nil || e.When.End.Event != "todo_closed" || e.When.End.Ref != "qa-todo-1" {
		t.Errorf("event end mapped wrong: %+v", e.When)
	}
	if e := byID["qa-any"]; e.Where.Mode != proto.AssistantEntryApplicabilityAny || e.Who.Mode != proto.AssistantEntryApplicabilityAny ||
		e.When.Mode != proto.AssistantEntryApplicabilityAny {
		t.Errorf("any mode not carried: %+v %+v %+v", e.Where, e.Who, e.When)
	}
	if e := byID["qa-unstated"]; e.Where.Mode != proto.AssistantEntryApplicabilityUnstated || e.Who.Mode != proto.AssistantEntryApplicabilityUnstated ||
		e.When.Mode != proto.AssistantEntryApplicabilityUnstated {
		t.Errorf("unstated mode not carried: %+v %+v %+v", e.Where, e.Who, e.When)
	}
}

// Every malformed applicability block drops its own entry while the valid sibling on the same page survives: the
// interface's existing per-entry rule, never a whole-page refusal.
func TestMemoryApplicabilityMalformedDropsOnlyEntry(t *testing.T) {
	good := wire.MemoryEntry{ID: "qa-good", Text: "qa: the valid sibling stays", Status: "active"}
	tooManyPlaces := make([]wire.MemoryPlaceRef, memoryApplicabilityPlacesMost+1)
	for i := range tooManyPlaces {
		tooManyPlaces[i] = wire.MemoryPlaceRef{Kind: "space", ID: fmt.Sprintf("qa-place-%02d", i)}
	}
	tooManyExecutors := []string{"main", "main", "leader", "worker", "background"} // five entries against maxItems 4
	cases := map[string]*wire.MemoryEntry{
		"where unknown mode": {ID: "qa-bad", Text: "qa: bad where mode", Status: "active",
			Where: &wire.MemoryWhere{Mode: "everywhere"}},
		"where unknown place kind": {ID: "qa-bad", Text: "qa: bad place kind", Status: "active",
			Where: &wire.MemoryWhere{Mode: "limited", Places: []wire.MemoryPlaceRef{{Kind: "continent", ID: "qa-x"}}}},
		"where bad place id": {ID: "qa-bad", Text: "qa: bad place id", Status: "active",
			Where: &wire.MemoryWhere{Mode: "limited", Places: []wire.MemoryPlaceRef{{Kind: "project", ID: "bad id!"}}}},
		"where empty place id": {ID: "qa-bad", Text: "qa: empty place id", Status: "active",
			Where: &wire.MemoryWhere{Mode: "limited", Places: []wire.MemoryPlaceRef{{Kind: "project", ID: ""}}}},
		"where overlong place name": {ID: "qa-bad", Text: "qa: long name", Status: "active",
			Where: &wire.MemoryWhere{Mode: "limited", Places: []wire.MemoryPlaceRef{{Kind: "project", ID: "qa-p", Name: strings.Repeat("n", memoryPlaceNameMost+1)}}}},
		"where too many places": {ID: "qa-bad", Text: "qa: many places", Status: "active",
			Where: &wire.MemoryWhere{Mode: "limited", Places: tooManyPlaces}},
		"where too many excluded": {ID: "qa-bad", Text: "qa: many excluded", Status: "active",
			Where: &wire.MemoryWhere{Mode: "limited", Excluded: tooManyPlaces}},
		"who unknown mode": {ID: "qa-bad", Text: "qa: bad who mode", Status: "active",
			Who: &wire.MemoryWho{Mode: "specific"}},
		"who unknown executor": {ID: "qa-bad", Text: "qa: bad executor", Status: "active",
			Who: &wire.MemoryWho{Mode: "limited", Executors: []string{"admin"}}},
		"who too many executors": {ID: "qa-bad", Text: "qa: many executors", Status: "active",
			Who: &wire.MemoryWho{Mode: "limited", Executors: tooManyExecutors}},
		"when unknown mode": {ID: "qa-bad", Text: "qa: bad when mode", Status: "active",
			When: &wire.MemoryWhen{Mode: "forever"}},
		"when bad start shape": {ID: "qa-bad", Text: "qa: bad start", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", Start: "2026/12/06"}},
		"when impossible start date": {ID: "qa-bad", Text: "qa: impossible start", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", Start: "2026-02-30"}},
		"when empty end block": {ID: "qa-bad", Text: "qa: empty end", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{}}},
		"when unknown end event": {ID: "qa-bad", Text: "qa: bad event", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "task_done"}}},
		"when bad end date": {ID: "qa-bad", Text: "qa: bad end date", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Date: "2026-13-01"}}},
		"when overlong end ref": {ID: "qa-bad", Text: "qa: long ref", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: strings.Repeat("r", memoryWhenEndRefMost+1)}}},
		"when overlong end label": {ID: "qa-bad", Text: "qa: long label", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Label: strings.Repeat("l", memoryWhenEndLabelMost+1)}}},
	}
	for name, bad := range cases {
		t.Run(name, func(t *testing.T) {
			page := wire.MemoryEntriesResult{Tagged: true, Entries: []wire.MemoryEntry{good, *bad}}
			b := memoryExtensionBatchOf([]wire.MemoryEntriesResult{page})
			if got := memoryWireIDs(b); !slices.Equal(got, []string{"qa-good"}) {
				t.Fatalf("kept %v, want only qa-good (the malformed entry must be dropped alone)", got)
			}
		})
	}
}

// The date validator accepts the three precisions and real calendar dates only.
func TestMemoryApplicabilityDateOK(t *testing.T) {
	for _, s := range []string{"", "2026", "2026-12", "2026-12-06", "2000-02-29"} {
		if !memoryApplicabilityDateOK(s) {
			t.Errorf("date %q should be valid", s)
		}
	}
	for _, s := range []string{"2026-13", "2026-02-30", "2026-1", "2026-12-6", "2026/12/06", "next week", "2026-12-06T00:00:00Z"} {
		if memoryApplicabilityDateOK(s) {
			t.Errorf("date %q should be invalid", s)
		}
	}
}

// The triple is carried but never participates in selection in this package version: the same entries with and
// without valid blocks assemble to the identical carried ids. This pins the H1 boundary (filtering is H2).
func TestMemoryApplicabilityDoesNotChangeAssembly(t *testing.T) {
	mk := func(withBlocks bool) []wire.MemoryEntry {
		out := make([]wire.MemoryEntry, 0, 24)
		for i := range 24 {
			w := wire.MemoryEntry{ID: fmt.Sprintf("qa-inv-%02d", i), Text: fmt.Sprintf("qa invariant rule number %02d "+strings.Repeat("x", 120), i),
				Status: "active", Standing: true}
			if withBlocks {
				w.Where = &wire.MemoryWhere{Mode: "limited", Places: []wire.MemoryPlaceRef{{Kind: "project", ID: "qa-project-a"}}}
				w.Who = &wire.MemoryWho{Mode: "limited", Executors: []string{"main"}}
				w.When = &wire.MemoryWhen{Mode: "limited", Start: "2026-01-01", End: &wire.MemoryWhenEnd{Date: "2027-01-01"}}
			}
			out = append(out, w)
		}
		return out
	}
	assemble := func(entries []wire.MemoryEntry) []string {
		b := memoryExtensionBatchOf([]wire.MemoryEntriesResult{{Tagged: true, Entries: entries}})
		f := standingMain
		f.ExtensionStanding = memoryExtensionStandingCeiling
		return entryIDList(assembleEntries(b.assistantEntries(), f, knownGeneral).Entries)
	}
	plain := assemble(mk(false))
	blocked := assemble(mk(true))
	if !slices.Equal(plain, blocked) {
		t.Errorf("assembly changed with applicability blocks:\nplain   %v\nblocked %v", plain, blocked)
	}
	if len(plain) != 24 {
		t.Errorf("all 24 fixture entries should fit the ceiling, got %d", len(plain))
	}
}

// H5 acceptance at the redesign's estimated full-condition size (~16,700 bytes): with the 32768 tier chosen the whole
// set is carried with zero skipped; the older tiers leave entries out, and an extension-stated budget is carried as
// written up to the new ceiling.
func TestMemoryExtensionStandingTier32768FitsAbout16700Bytes(t *testing.T) {
	const n, size = 100, 167 // 100 * 167 = 16,700 bytes
	wireEntries := make([]wire.MemoryEntry, 0, n)
	for i := range n {
		wireEntries = append(wireEntries, wire.MemoryEntry{
			ID: fmt.Sprintf("qa-h5-%02d", i), Text: strings.Repeat("r", size), Status: "active", Standing: true,
		})
	}
	b := memoryExtensionBatchOf([]wire.MemoryEntriesResult{{Tagged: true, Entries: wireEntries}})
	if len(b.Entries) != n {
		t.Fatalf("decode kept %d of %d", len(b.Entries), n)
	}
	pe := b.assistantEntries()

	// The owner selects 32768 and the extension states no budget: the choice is the budget.
	if budget := b.standingBudget(32768); budget != 32768 {
		t.Fatalf("standingBudget(32768, none stated) = %d, want 32768", budget)
	}
	f := standingMain
	f.ExtensionStanding = b.standingBudget(32768)
	a := assembleEntries(pe, f, knownGeneral)
	if len(a.Entries) != n {
		t.Errorf("32768 tier carried %d of %d (skipped %d); the ~16,700-byte set must fit whole",
			len(a.Entries), n, n-len(a.Entries))
	}
	total := 0
	for _, e := range a.Entries {
		total += len(e.Text)
	}
	if total != n*size {
		t.Errorf("carried %d bytes, want %d", total, n*size)
	}

	// The same set under each older tier drops whole entries (uniform 167-byte entries).
	for _, c := range []struct {
		tier, want int
	}{
		{4096, 24},  // 24 * 167 = 4008
		{8192, 49},  // 49 * 167 = 8183
		{16384, 98}, // 98 * 167 = 16366
		{32768, 100},
	} {
		f := standingMain
		f.ExtensionStanding = c.tier
		got := assembleEntries(pe, f, knownGeneral)
		if len(got.Entries) != c.want {
			t.Errorf("tier %d carried %d entries, want %d", c.tier, len(got.Entries), c.want)
		}
	}

	// The extension states ~16,700 itself and the owner chose 32768: the stated budget holds as written (never
	// rounded or capped below it), so all entries still go.
	stated := memoryExtensionBatchOf([]wire.MemoryEntriesResult{{Tagged: true, StandingBytes: n * size, Entries: wireEntries}})
	if budget := stated.standingBudget(32768); budget != n*size {
		t.Errorf("stated %d under the 32768 choice = %d, want %d", n*size, budget, n*size)
	}
	f2 := standingMain
	f2.ExtensionStanding = stated.standingBudget(32768)
	if got := assembleEntries(stated.assistantEntries(), f2, knownGeneral); len(got.Entries) != n {
		t.Errorf("stated budget chain carried %d of %d", len(got.Entries), n)
	}
}
