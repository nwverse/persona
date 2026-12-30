package kbtools

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestStandingPagesVerifyLiveOriginals(t *testing.T) {
	h := newHost(t)
	write := platformtest.ArchiveWriter(h.e.Store.Dir)
	write(t, "projects/example/meta.json", `{"slug":"example"}`)
	write(t, "projects/personal/meta.json", `{"slug":"personal","local_only":true}`)
	put := func(id, body string, projects []string, shared bool) string {
		tags := []string{kb.RememberTag}
		if shared {
			tags = append(tags, kb.WorkerShareTag)
		}
		if _, err := h.e.PutUserDoc(kb.DocWrite{ID: kbwire.DocID(id), Title: "Example", Body: body, Tags: tags, Projects: projects}, time.Now()); err != nil {
			t.Fatal(err)
		}
		doc, _ := h.e.Store.Item(kb.KindDoc, id)
		return kb.RememberSource(doc)
	}
	rule := put("rule", "Keep receipts", nil, true)
	project := put("status", "In review", []string{"example"}, true)
	personal := put("home", "Personal", []string{"personal"}, true)
	private := put("private", "Private", []string{"example"}, false)
	allowed := true
	calls := 0
	read := func(scene wire.MemoryCallerScene, slug, ref string) int {
		var projects, subjects []string
		layer := "interaction_rule"
		if slug != "" {
			projects = []string{slug}
			subjects = []string{"project:" + slug}
			layer = "domain_principle"
		}
		r := semanticReadFunc(func(p wire.MemoryEntriesParams, owner bool) []wire.MemoryEntriesResult {
			calls++
			if !owner || p.Query != "" || len(p.Layers) != 2 {
				t.Fatal(p)
			}
			return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{{ID: "page", Text: "A complete page", Status: "active", Standing: true, Domain: "general", Layer: layer, Subjects: subjects, Observation: true, SourceRef: ref, SourceRefs: []string{ref}}}}}
		})
		s := memoryapp.NewScene("", "", projects, "").WithCallerScene(scene).WithQuery("do not send")
		return len(LiveStandingPages(t.Context(), h.e, s, ReadStandingPages(t.Context(), r, s), func(_ context.Context, text string) bool { return allowed && text == "Keep receipts" }))
	}
	owner := wire.MemoryCallerSceneOwnerLeader
	if read(wire.MemoryCallerSceneOwnerMain, "", rule) != 1 || read(owner, "example", project) != 1 {
		t.Fatal("authorized page hidden")
	}
	if read(wire.MemoryCallerSceneDevAgentHandoff, "example", project) != 0 || calls != 2 {
		t.Fatal("worker reached provider")
	}
	if read(owner, "personal", personal) != 0 || read(owner, "example", personal) != 0 || read(owner, "example", private) != 0 || read(owner, "", project) != 0 {
		t.Fatal("scope leak")
	}
	allowed = false
	if read(owner, "", rule) != 0 {
		t.Fatal("withdrawn rule delivered")
	}
	put("status", "Finished", []string{"example"}, true)
	if read(owner, "example", project) != 0 {
		t.Fatal("edited source delivered")
	}
}
