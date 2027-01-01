//go:build herdrlive

package node

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/reclaim"
	"github.com/nwverse/persona/server/internal/rpc"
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
	w, err := c.WorkspaceCreate(ctx, home, "persona-reclaim-workspace")
	if err != nil {
		t.Fatal(err)
	}
	p, err := c.TabCreate(ctx, w.Workspace.ID, home, "persona-reclaim-fixture")
	if err != nil {
		t.Fatal(err)
	}
	ref := n.hosts.Ref(p.RootPane.ID)
	if err := c.PaneSendText(ctx, ref.ID, "printf '%s%s\\n' persona-reclaim- archive-proof"); err != nil {
		t.Fatal(err)
	}
	if err := c.PaneSendKeys(ctx, ref.ID, "enter"); err != nil {
		t.Fatal(err)
	}
	id := sidA
	if err := c.PaneReportMetadata(ctx, ref.ID, "persona", map[string]*string{reclaim.TabToken: &id}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	waitWithin(t, 3*time.Second, "fixture pane to become eligible", func() bool {
		visible, err := c.PaneRead(ctx, ref.ID, "recent", 24)
		if err == nil && strings.Contains(visible, "persona-reclaim-archive-proof") {
			n.reclaimer().Automatic(time.Hour, false).Round(ctx, start)
		}
		ok := n.terminals.Timed(ref.String())
		return ok
	})
	if got := n.reclaimer().Automatic(time.Hour, false).Round(ctx, start.Add(time.Minute)); len(got) != 0 {
		t.Fatalf("closed during grace period: %v", got)
	}
	reclaimManagerReplies(t, n, time.Hour, true)
	if got := n.reclaimer().Automatic(time.Hour, false).Round(ctx, start.Add(time.Hour)); len(got) != 0 {
		t.Fatalf("manager denied reclaim but node closed %v", got)
	}
	if snap, err := c.Snapshot(ctx); err != nil || len(snap.Panes) != 2 {
		t.Fatalf("expected both panes after denial: %v", err)
	}
	if got := n.reclaimer().Automatic(time.Hour, false).Round(ctx, start.Add(time.Hour+time.Minute)); len(got) != 0 {
		t.Fatalf("manager query failed but node closed %v", got)
	}
	if snap, err := c.Snapshot(ctx); err != nil || len(snap.Panes) != 2 {
		t.Fatalf("expected both panes after manager error: %v", err)
	}
	if got := n.reclaimer().Automatic(time.Hour, false).Round(ctx, start.Add(time.Hour+2*time.Minute)); len(got) != 1 || got[0] != ref.String() {
		t.Fatalf("expected fixture pane to close: %v", got)
	}
	files, err := filepath.Glob(filepath.Join(n.dir, "finished-terminal-tails", "*.txt"))
	if err != nil || len(files) != 1 {
		t.Fatalf("tail archive count %d: %v", len(files), err)
	}
	tail, err := os.ReadFile(files[0])
	if err != nil || !strings.Contains(string(tail), "persona-reclaim-archive-proof") {
		t.Fatalf("archive did not preserve fixture output: %v", err)
	}
	snap, err := c.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Panes) != 1 {
		t.Fatalf("expected workspace's original pane to remain, got %d panes", len(snap.Panes))
	}
	for _, pane := range snap.Panes {
		if strings.EqualFold(pane.PaneID, ref.ID) {
			t.Fatal("fixture pane is still present")
		}
	}
	t.Logf("archived one tail and closed fixture pane %s; %d panes remain", ref.ID, len(snap.Panes))
}

func reclaimManagerReplies(t *testing.T, n *Node, grace time.Duration, includeError bool) {
	t.Helper()
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	n.peer = rpc.New("node", a)
	manager := rpc.New("manager", b)
	decisions := make(chan *bool, 3)
	allowed, denied := true, false
	decisions <- &denied
	if includeError {
		decisions <- nil
	}
	decisions <- &allowed
	manager.OnRequest = func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		var q assistantwire.TerminalReclaimQuery
		if method != assistantwire.NodeTerminalReclaim || json.Unmarshal(raw, &q) != nil ||
			string(q.SessionID) != sidA || q.GraceSeconds != int64(grace/time.Second) {
			return nil, errors.New("unexpected reclaim request")
		}
		select {
		case allowed := <-decisions:
			if allowed == nil {
				return nil, errors.New("manager could not check retention")
			}
			return assistantwire.TerminalReclaimReply{Allowed: *allowed}, nil
		default:
			return nil, errors.New("unexpected extra reclaim request")
		}
	}
	go n.peer.Serve(t.Context(), a)
	go manager.Serve(t.Context(), b)
}
