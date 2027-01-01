package terminal

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
)

type stopInventory struct {
	StopInventory
	View
	StopTarget
	book            *panes.PaneBook
	refresh, absent error
}

func (i stopInventory) RefreshPaneStrict(context.Context, string) error { return i.refresh }

func (i stopInventory) Agent(id string) (host.Agent, bool) { return i.book.View().AgentOK(id) }

func (i stopInventory) AbsentVerdict(string, string) error { return i.absent }

func TestRecheckStopPane(t *testing.T) {
	changedErr := errors.New("terminal_changed")
	absentErr := errors.New("companion_moved")
	refreshErr := errors.New("host_down")
	check := func(owner string, refresh, absent error) (bool, error) {
		agents := map[string]host.Agent{}
		if owner != "" {
			agents[owner] = host.Agent{PaneID: "w1:p1"}
		}
		book := panes.SeededForTest(map[string]string{"w1:p1": owner}, agents, nil)
		inv := stopInventory{book: &book, refresh: refresh, absent: absent}
		var stop Stops
		stop.input.pane.view, stop.local.source, stop.target, stop.local.panes = inv, inv, inv, &book
		return stop.recheckStopPane(t.Context(), "s1", "s1", "w1:p1", func() error { return changedErr })
	}

	t.Run("refresh failure blocks without touching pane", func(t *testing.T) {
		proceed, err := check("s1", refreshErr, nil)
		if proceed || !errors.Is(err, refreshErr) {
			t.Fatalf("got (%v, %v), want (false, %v)", proceed, err, refreshErr)
		}
	})

	t.Run("pane changed refuses", func(t *testing.T) {
		proceed, err := check("s2", nil, nil)
		if proceed || !errors.Is(err, changedErr) {
			t.Fatalf("got (%v, %v), want (false, %v)", proceed, err, changedErr)
		}
	})

	t.Run("gone invokes absent verdict", func(t *testing.T) {
		proceed, err := check("", nil, absentErr)
		if proceed || !errors.Is(err, absentErr) {
			t.Fatalf("got (%v, %v), want (false, %v)", proceed, err, absentErr)
		}
	})

	t.Run("confirmed proceeds", func(t *testing.T) {
		proceed, err := check("s1", nil, nil)
		if !proceed || err != nil {
			t.Fatalf("got (%v, %v), want (true, nil)", proceed, err)
		}
	})
}
