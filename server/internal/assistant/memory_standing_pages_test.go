package assistant

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/kbtools/kbtoolstest"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/extmgr"
)

type slowStandingReader struct {
	kbtoolstest.SceneReader
	on    bool
	calls atomic.Int32
}

func (r *slowStandingReader) StandingProjects() ([]string, bool) { return nil, r.on }
func (r *slowStandingReader) PrimaryMemorySceneReads(ctx context.Context, _ extmgr.MemoryReadBounds, _ wire.MemoryEntriesParams, _ bool) []extmgr.MemorySourceRead {
	r.calls.Add(1)
	<-ctx.Done()
	return nil
}

func TestPrimaryStandingOffAndTimeout(t *testing.T) {
	s, _ := memoryExtensionService(t, true)
	r := &slowStandingReader{}
	r.Configured = true
	s.setMemorySources(r)
	s.knowledge = nil
	v := s.live.standing.Open("machine", "session", "")
	f := assembleFor{SpaceKnown: true, Scene: memoryapp.NewScene("", "", nil, "").WithCallerScene(wire.MemoryCallerSceneOwnerMain)}
	old := memoryExtensionBatch{Tagged: true}
	if !s.primaryStanding(t.Context(), f, old, v).Tagged || r.calls.Load() != 0 {
		t.Fatal("off changed original batch")
	}
	r.on = true
	start := time.Now()
	got := s.primaryStanding(t.Context(), f, old, v)
	s.primaryStanding(t.Context(), f, old, v)
	t.Logf("slow reader skipped in %s", time.Since(start))
	if r.calls.Load() != 1 || len(got.Entries) != 0 || time.Since(start) > 500*time.Millisecond {
		t.Fatal("unbounded standing read")
	}
}

func TestSessionPagesOnceUntilRecovery(t *testing.T) {
	s, _ := memoryExtensionService(t, true)
	text := "First line\n" + strings.Repeat("Full page. ", 180)
	calls := 0
	load := func() []memoryapp.Entry {
		calls++
		return qaSourceEntries(wire.MemoryEntry{ID: "page", Standing: true, Domain: "general", Layer: "interaction_rule", Text: text, Observation: true})
	}
	render := func(session, checkpoint string) string {
		v := s.live.standing.Open("machine", session, checkpoint)
		entries := v.SessionPages("owner", 1, load)
		f := assembleFor{Role: memoryapp.RoleStanding, MemoryRole: "main", MemoryMain: true, SpaceKnown: true, renderStanding: true, Scene: memoryapp.NewScene("", "", nil, "").WithCallerScene(wire.MemoryCallerSceneOwnerMain)}
		b := memoryExtensionBatch{Entries: entries, Tagged: true, sessionPages: true}
		section, _ := memoryapp.StandingPages(s.assembleExtension(t.Context(), f, b).Entries, "English")
		return section
	}
	old := render("one", "")
	if !strings.Contains(old, strings.TrimSpace(text)) {
		t.Fatalf("incomplete page: %q", old)
	}
	text = "Revised page"
	if render("one", "") != old || calls != 1 {
		t.Fatal("reread within session")
	}
	if !strings.Contains(render("one", "compact"), text) || !strings.Contains(render("two", ""), text) || calls != 3 {
		t.Fatal("missing new version")
	}
	v := s.live.standing.Open("machine", "two", "")
	if len(v.SessionPages("other", 1, load)) != 0 || len(v.SessionPages("owner", 2, load)) != 0 {
		t.Fatal("reused revoked page")
	}
}
