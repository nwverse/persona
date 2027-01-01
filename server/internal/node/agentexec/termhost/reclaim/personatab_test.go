package reclaim

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
)

// TestHerdrTabRecordOnMove pins the named tab mark: the same window's first move writes once, re-entry writes nothing,
// another pane and a missing record write nothing.
func TestHerdrTabRecordOnMove(t *testing.T) {
	pane := herdr.QualifyID("work", "w1:p1")

	s := recordtest.New(nil)
	var calls int
	recordtest.OnSave(s, func(string, recordtest.Row) { calls++ })
	recordtest.Set(s, sidA, recordtest.Row{Launcher: "claude", Pane: pane})
	s.MarkHerdrTab(sidA, pane)
	if calls != 1 {
		t.Fatalf("first mark wrote %d times, want 1", calls)
	}
	s.MarkHerdrTab(sidA, pane)
	if calls != 1 {
		t.Fatalf("re-entry wrote %d times, want 0 more", calls-1)
	}
	s.MarkHerdrTab(sidA, "w1:p2")
	s.MarkHerdrTab(sidB, pane)
	if calls != 1 {
		t.Fatalf("other pane or missing row wrote %d times, want 0 more", calls-1)
	}

	n, _, home := keptAgent(t)
	recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude", Cwd: home, PersonaTab: true, Pane: pane})
	recordtest.Put(n.state, sidB, recordtest.Row{Launcher: "claude", Cwd: home, Pane: pane})
	var moved int
	recordtest.OnSave(n.state, func(id string, v recordtest.Row) {
		if id == sidB && v.PersonaTab {
			moved++
		}
	})
	hh := n.hosts.Get(host.Herdr).(*classic.Host)
	n.MoveTab(t.Context(), hh, pane, sidA, sidB)
	if moved != 1 {
		t.Fatalf("the move wrote the new id %d times, want 1", moved)
	}
	n.MoveTab(t.Context(), hh, pane, sidA, sidB)
	if moved != 1 {
		t.Fatalf("the re-entrant move wrote %d times, want 0 more", moved-1)
	}
}

// Only the assistant's worktree.create (for_agent) marks the first shell; the user's New worktree marks nothing.
func TestMarkWorktreeShellOnlyForAgents(t *testing.T) {
	n, f, _ := keptAgent(t)
	h := n.hosts.Get(host.Herdr)
	created := &host.Created{SpaceID: "w5", SlotID: "w5:t1", Pane: host.PaneRef{Kind: host.Herdr, ID: "w5:p1"}}
	n.MarkWorktreeShell(context.Background(), h, created)
	if got := f.trace("pane.report_metadata"); len(got) != 0 {
		t.Fatalf("the user's worktree was marked: %q", got)
	}
	n.MarkWorktreeShell(WithAgentWorktree(context.Background(), true), h, created)
	got := f.trace("pane.report_metadata")
	if len(got) != 1 || !strings.Contains(got[0], `"pane_id":"w5:p1"`) || !strings.Contains(got[0], WorktreeToken) {
		t.Fatalf("report_metadata %q", got)
	}
}
