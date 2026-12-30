package knowledge

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestStandingOriginalGrants(t *testing.T) {
	e := &kb.Engine{Store: &kb.Store{Dir: t.TempDir()}}
	write := platformtest.ArchiveWriter(e.Store.Dir)
	write(t, "projects/example/meta.json", `{"slug":"example"}`)
	write(t, "projects/personal/meta.json", `{"slug":"personal","local_only":true}`)
	put := func(id, project, body string) string {
		if _, err := e.PutUserDoc(kb.DocWrite{ID: kbwire.DocID(id), Title: "Example", Body: body, Tags: []string{kb.RememberTag}, Projects: []string{project}}, time.Now()); err != nil {
			t.Fatal(err)
		}
		doc, _ := e.Store.Item(kb.KindDoc, id)
		return kb.RememberSource(doc)
	}
	a := put("status", "example", "In review")
	b := put("home", "personal", "Private")
	grants := func() map[string][]string {
		return (&Component{}).StandingEvidence(t.Context(), e, []string{"example", "personal"})
	}
	g := grants()
	if len(g[a]) != 2 || g[a][0] != "example" || g[b] != nil || g["project:personal"] != nil {
		t.Fatal(g)
	}
	put("status", "example", "Finished")
	if grants()[a][1] == g[a][1] {
		t.Fatal("stale grant")
	}
}
