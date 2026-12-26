package memoryapp

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestHandoffDedupePreservesSources(t *testing.T) {
	old := proto.AssistantEntry{ID: ExtensionEntryIDPrefix + "legacy", MemoryExtension: "pool", Text: "Use Go for builds"}
	shared := proto.AssistantEntry{ID: ExtensionEntryIDPrefix + "shared", MemoryExtension: "primary", Text: "  USE\tgo\nfor\u00a0builds "}
	other := proto.AssistantEntry{ID: ExtensionEntryIDPrefix + "other", MemoryExtension: "primary", Text: "Use Go for tests"}
	entries := MergeHandoff([]proto.AssistantEntry{old}, []proto.AssistantEntry{shared, other, old})

	store := &qaDeliveryStore{}
	if err := RecordDeliveries(t.Context(), store, proto.AssistantMemoryDelivery{}, entries); err != nil {
		t.Fatal(err)
	}
	if len(store.inserts) != 2 ||
		store.inserts[0].extension != "pool" || !slices.Equal(store.inserts[0].ids, []string{"legacy"}) ||
		store.inserts[1].extension != "primary" || !slices.Equal(store.inserts[1].ids, []string{"other", "shared"}) {
		t.Errorf("delivery sources = %+v", store.inserts)
	}

	got := RenderEntries(entries, "English")
	if want := RenderEntries([]proto.AssistantEntry{old, other}, "English"); got != want || !strings.Contains(got, "\n1. Use Go for builds\n2. Use Go for tests\n") {
		t.Errorf("rendered handoff = %q, want %q", got, want)
	}
	if ids := EntryIDs(entries); !slices.Equal(ids, []string{string(old.ID), string(shared.ID), string(other.ID)}) {
		t.Errorf("brief source IDs = %v", ids)
	}
}
