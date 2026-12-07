//go:build herdrlive

package node

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
)

func TestLiveHerdrReclaimTail(t *testing.T) {
	socket := os.Getenv("PERSONA_RECLAIM_TEST_SOCKET")
	if socket == "" {
		t.Skip("requires a disposable Herdr test socket")
	}
	ctx := t.Context()
	n, home := testNode(t)
	c := &herdr.Client{Socket: socket}
	initial, err := c.Snapshot(ctx)
	if err != nil || len(initial.Panes) != 0 || len(initial.Workspaces) != 0 {
		t.Fatalf("requires an empty disposable Herdr instance: %v", err)
	}
	n.hosts = herdrHosts(c)
	h := n.hosts.Get(host.Herdr)
	w, err := c.WorkspaceCreate(ctx, home, "persona-reclaim-workspace")
	if err != nil {
		t.Fatal(err)
	}
	p, err := c.TabCreate(ctx, w.Workspace.ID, home, "persona-reclaim-fixture")
	if err != nil {
		t.Fatal(err)
	}
	ref := n.hosts.Ref(p.RootPane.ID)
	if err := n.saveFinishedTerminalTail(ctx, h, ref, sidA); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(n.dir, "finished-terminal-tails", "*.txt"))
	if err != nil || len(files) != 1 {
		t.Fatalf("tail archive count %d: %v", len(files), err)
	}
	if err := h.(host.Organizer).Close(ctx, ref, w.Workspace.ID, p.Tab.ID); err != nil {
		t.Fatal(err)
	}
	snap, err := c.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, pane := range snap.Panes {
		if strings.EqualFold(pane.PaneID, ref.ID) {
			t.Fatal("fixture pane is still present")
		}
	}
	t.Logf("archived one tail and closed fixture pane %s; %d panes remain", ref.ID, len(snap.Panes))
}
