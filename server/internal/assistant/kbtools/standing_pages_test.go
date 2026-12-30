package kbtools

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
)

func TestStandingPagesVerifyLiveOriginals(t *testing.T) {
	calls := 0
	text := strings.Repeat("Keep receipts.\n", 1800)
	reader := semanticReadFunc(func(p wire.MemoryEntriesParams, owner bool) []wire.MemoryEntriesResult {
		calls++
		if !owner || p.Query != "" {
			t.Fatal(p)
		}
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{{ID: "page", Text: text, Status: "active", Standing: true, Domain: "general", Layer: "domain_principle", Subjects: []string{"project:example"}}}}}
	})
	read := func(c wire.MemoryCallerScene, project string) []memoryapp.Entry {
		scene := memoryapp.NewScene("", "", []string{project}, "").WithCallerScene(c).WithQuery("do not send")
		return ReadStandingPages(t.Context(), reader, scene)
	}
	if got := read(wire.MemoryCallerSceneOwnerLeader, "example"); len(got) != 1 || got[0].Assistant("").Text != strings.TrimSpace(text) {
		t.Fatal("incomplete page")
	}
	if len(read(wire.MemoryCallerSceneOwnerLeader, "other")) != 0 || len(read(wire.MemoryCallerSceneDevAgentHandoff, "example")) != 0 || calls != 2 {
		t.Fatal("scope leak")
	}
}
