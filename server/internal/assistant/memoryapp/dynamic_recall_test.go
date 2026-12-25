package memoryapp_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
)

func TestSceneDynamicWithRecallMergesAndDedupsWithinBudget(t *testing.T) {
	scene := memoryapp.NewScene("", "general", nil, "").WithQuery("check service-alpha")
	entry, ok, _ := memoryapp.FromWire(wire.MemoryEntry{
		ID:       "e-1",
		Text:     "service-alpha listens on port 9090",
		Status:   "active",
		Subjects: []string{"service-alpha"},
		Rank:     800,
	})
	if !ok {
		t.Fatal("expected valid wire entry")
	}
	entry = entry.AtSource("ext-a", true, false)

	dedup := memrecall.NewTurnDedup()
	norm := func(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

	recallLines := []string{
		"Verify read-only facts before editing.",
		"service-alpha listens on port 9090",
	}
	section, _ := scene.DynamicWithRecall(recallLines, []memoryapp.Entry{entry}, "en", 256, dedup, norm, func(memoryapp.Entry) string { return "" }, func() []string { return nil })
	if !strings.Contains(section, "Verify read-only facts before editing.") {
		t.Fatalf("missing unified recall line:\n%s", section)
	}
	if strings.Count(section, "service-alpha listens on port 9090") != 1 {
		t.Fatalf("duplicate line across unified recall and entity pool:\n%s", section)
	}
}

func TestFormatStyleHitsDeterministicOrderAndCap(t *testing.T) {
	hits := []memoryapp.StyleHit{
		{Category: "person", Slug: "p2", Name: "Jordan", Style: "concise", LongestHit: 4, Relevance: 10},
		{Category: "person", Slug: "p1", Name: "Alex", Style: "direct", LongestHit: 6, Relevance: 5},
		{Category: "chat", Slug: "c1", Name: "Ops Room", Style: "bulleted", LongestHit: 6, Relevance: 9},
	}
	lines := memoryapp.FormatStyleHits(hits, 2, "en")
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2", len(lines))
	}
	if !strings.Contains(lines[0], "Ops Room") || !strings.Contains(lines[1], "Alex") {
		t.Fatalf("unexpected hit ordering: %+v", lines)
	}
}
