package assistant

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
)

func memoryWireIDs(b memoryExtensionBatch) []string {
	out := make([]string, 0, len(b.Entries))
	for _, e := range b.Entries {
		out = append(out, e.ID)
	}
	return out
}

// Categories go through as written (an unknown one makes the entry not known downstream); subjects become tags, on one line, the empty, the over-long and repeated ones dropped, at most 16.
func TestMemoryExtensionBatchOfFields(t *testing.T) {
	subjects := []string{" budget\n envelope ", "", "budget envelope", strings.Repeat("y", memoryapp.EntrySubjectMost+1)}
	for i := range memoryapp.EntrySubjectsMost + 2 {
		subjects = append(subjects, fmt.Sprintf("qa-subject-%d", i))
	}
	w := wire.MemoryEntry{ID: "qa-fields", Text: "qa: fields", Status: "active", Categories: []string{"qa-not-a-category"}, Facet: "workflow",
		Subjects: subjects, Where: &wire.MemoryWhere{Mode: "any"}}
	b := memoryExtensionBatchOf([]wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{w}}})
	if len(b.Entries) != 1 {
		t.Fatalf("entries %v", memoryWireIDs(b))
	}
	e := b.Entries[0]
	if e.Facet != "workflow" {
		t.Errorf("facet = %q, want workflow", e.Facet)
	}
	if e.Where == nil || e.Where.Mode != "any" {
		t.Errorf("applicability triple not carried onto the assembler entry: %+v", e.Where)
	}
	if !slices.Equal(e.Categories, []string{"qa-not-a-category"}) {
		t.Errorf("categories %v, want them as written", e.Categories)
	}
	if len(e.Tags) != memoryapp.EntrySubjectsMost || e.Tags[0] != "budget envelope" || e.Tags[1] != "qa-subject-0" {
		t.Errorf("tags %q", e.Tags)
	}
	// The mapped entry is the adapter's input: from a tagged batch an unknown category makes it not known.
	s, _ := memoryExtensionService(t, true)
	if u := s.memoryExtensionUses(t.Context(), true)(b.assistantEntries()[0]); u.Known {
		t.Errorf("an unknown category: %+v, want not known", u)
	}
	// Its subjects bear on a task naming them (entryRelevant reads tags).
	if !memoryapp.EntryRelevant(b.assistantEntries()[0], "review the budget envelope this week") {
		t.Error("a task naming a subject: not relevant")
	}
}

// Every page reaches the cache, including entries beyond the former 1,000-entry prefix.
func TestMemoryExtensionBatchOfComplete(t *testing.T) {
	var pages []wire.MemoryEntriesResult
	for p := range 121 {
		page := wire.MemoryEntriesResult{Tagged: true, HasMore: true}
		for i := range memoryExtensionPageLimit {
			page.Entries = append(page.Entries, wire.MemoryEntry{ID: fmt.Sprintf("qa-%d-%d", p, i), Text: "qa: filler", Status: "active"})
		}
		pages = append(pages, page)
	}
	b := memoryExtensionBatchOf(pages)
	if len(b.Entries) != 121*memoryExtensionPageLimit {
		t.Errorf("%d entries, want %d", len(b.Entries), 121*memoryExtensionPageLimit)
	}
	if b.Entries[len(b.Entries)-1].ID != "qa-0-0" {
		t.Errorf("most important %s, want the first answered", b.Entries[len(b.Entries)-1].ID)
	}
}
