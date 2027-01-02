package reclaim

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
)

const (
	sidA       = "0d000000-0000-4000-8000-00000000000a"
	sidB       = "0d000000-0000-4000-8000-00000000000b"
	panePrefix = "pane:"
)

type fixture struct {
	Flow
	grace    time.Duration
	override bool
	keptPane string
}

func (n *fixture) Starting(id string) bool                 { return false }
func (n *fixture) Kept(pane string) bool                   { return pane == n.keptPane }
func (n *fixture) NotifySessions()                         {}
func (n *fixture) RestartBoundaryForPane(string) time.Time { return time.Time{} }
func (n *fixture) StartingSession(string) bool             { return false }
func (n *fixture) RefreshPaneStrict(context.Context, string) error {
	panic("unexpected reclaim of a bound session")
}
func (n *fixture) RefreshHostInventory(ctx context.Context, _ bool, only ...host.Host) error {
	if len(only) == 0 {
		only = n.hosts.All()
	}
	for _, h := range only {
		l, err := h.Snapshot(ctx)
		if err != nil {
			return err
		}
		err = n.panes.AcceptLayout(n.panes.View().Epoch(), h.Kind(), 0, panes.NewLayout(nil, nil, l.Panes, l.PaneIndex, time.Now()))
		if err != nil {
			return err
		}
	}
	return nil
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	n := &fixture{}
	n.grace = testGrace
	n.Flow = Flow{local: NewLocal(&sync.Mutex{}, &Book{}, &panes.PaneBook{}, recordtest.New(nil), &termhost.Streams{}, n, n, nil, panePrefix),
		directory: sessionexec.NewDirectory(), inventory: n, announce: n, dir: t.TempDir()}
	return n
}

// A stopped agent's shell with a metadata mark and only zsh in front.
func keptAgent(t *testing.T) (*fixture, *fakeHerdr, string) {
	t.Helper()
	n := newFixture(t)
	f := newFakeHerdr(t)
	cwd := t.TempDir()
	n.hosts = host.NewRegistry(classic.NewHost(&herdr.Client{Socket: f.sock}, nil))
	recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude", Cwd: cwd})
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{shellPane("w1:p1", "w1:t1", "w1", cwd, sidA)}))
	zshInFront(f)
	if err := n.RefreshHostInventory(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	f.reset()
	return n, f, cwd
}
