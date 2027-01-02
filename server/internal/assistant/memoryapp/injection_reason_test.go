package memoryapp

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
)

func TestMainFactsWithInjectionsZeroReasonsDoNotLeakText(t *testing.T) {
	e, ok, _ := FromWire(wire.MemoryEntry{
		ID: "secret-1", Text: "Authorization: Bearer supersecretvalue123456",
		SourceRef: "chats/c1/summary.md", Layer: "fact", Status: "active",
	})
	if !ok {
		t.Fatal("invalid entry")
	}
	e = e.AtSource("archive", true, true)

	var logs []string
	note := func(reason string) { logs = append(logs, reason) }
	dedup := memrecall.NewTurnDedup()
	_, sent, injected := MainFactsWithInjections([]Entry{e}, "en", dedup, strings.ToLower, note)
	if len(sent) != 1 || len(injected) != 1 || len(logs) != 0 {
		t.Fatalf("sent=%d injected=%d", len(sent), len(injected))
	}
	_, sent, injected = MainFactsWithInjections([]Entry{e}, "en", dedup, strings.ToLower, note)
	if len(sent) != 0 || len(injected) != 0 || len(logs) != 1 || logs[0] != "already_injected" {
		t.Fatal("expected only a closed dedup reason")
	}
}

func TestMainFactsWithInjectionsDedupReason(t *testing.T) {
	w := wire.MemoryEntry{ID: "dup-1", Text: "Same fact body", SourceRef: "project:atlas/memory.jsonl", Layer: "fact", Status: "active"}
	e, ok, _ := FromWire(w)
	if !ok {
		t.Fatal("invalid entry")
	}
	e = e.AtSource("archive", true, true)
	dedup := memrecall.NewTurnDedup()
	logs := []string{}
	note := func(reason string) { logs = append(logs, reason) }
	MainFactsWithInjections([]Entry{e}, "en", dedup, strings.ToLower)
	_, _, injected := MainFactsWithInjections([]Entry{e}, "en", dedup, strings.ToLower, note)
	if len(injected) != 0 || len(logs) != 1 || !strings.Contains(logs[0], "already_injected") {
		t.Fatalf("injected=%d logs=%v", len(injected), logs)
	}
}
