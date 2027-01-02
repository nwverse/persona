//go:build !node_shard || node_codex

package node

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A busy Codex on the default manager terminal route with a ready app-server owner must be
// dispatched to the app-server queue path; without a matching live pane the #18551 lease
// fencing returns route_unavailable before any queue dispatch (#21867 acceptance).
func TestCodexTerminalQueueDispatchRequiresLivePaneAndBusyOwner(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.codexPool.Register(home, remoteRaw, "")

	// No terminal route in ctx: the existing non-terminal behavior owns the decision.
	use, err := n.codexTerminalQueueDispatch(context.Background(), id)
	if err != nil || use {
		t.Fatalf("without a terminal route use=%v err=%v", use, err)
	}

	// A terminal route whose pane does not match any live agent is fenced.
	deadRoute := proto.SessionRouteRef{Kind: proto.SessionRouteTerminal, ID: "herdr:w1:p404"}
	_, err = n.codexTerminalQueueDispatch(sessionexec.WithSessionRoute(context.Background(), deadRoute), id)
	if code := runtimeextras.RPCCode(err); code != sessionexec.CodeRouteUnavailable {
		t.Fatalf("stale terminal lease must be %s, got %v", sessionexec.CodeRouteUnavailable, err)
	}

	// Register a live Codex agent on the exact pane the route names, with the owner tracking
	// an active turn: dispatch must select the app-server queue path.
	pane := "herdr:w1:p7"
	route := proto.SessionRouteRef{Kind: proto.SessionRouteTerminal, ID: sessionexec.TerminalRouteID(pane)}
	seedLiveAgents(n, map[string]host.Agent{id: {Agent: "codex", PaneID: pane, AgentStatus: proto.StatusWorking}})

	// Owner exists but the fixture thread is idle right after connect: not busy yet.
	use, err = n.codexTerminalQueueDispatch(sessionexec.WithSessionRoute(context.Background(), route), id)
	if err != nil {
		t.Fatal(err)
	}
	if use {
		t.Fatal("idle owner must keep the terminal send path")
	}

	c := fixtureRemote(n, "one")
	fixtureTurn(c, remoteRaw, "dispatch-turn")

	use, err = n.codexTerminalQueueDispatch(sessionexec.WithSessionRoute(context.Background(), route), id)
	if err != nil || !use {
		t.Fatalf("busy owner with a live leased pane must use the queue path: use=%v err=%v", use, err)
	}
}

// The selected terminal-route helper reuses sendCodex: on a busy owner it performs
// thread/queue/add, marks the queued receipt and warms the projection cache, without any
// terminal prompt. This is the exact call sendLocked makes after codexTerminalQueueDispatch.
func TestCodexTerminalQueueHelperAddsPersistentQueueAndProjects(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, c := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.codexPool.Register(home, remoteRaw, "")
	if err := n.sender().Send(context.Background(), id, "seed", nil, inputwire.SendOptions{}); err != nil {
		t.Fatal(err)
	}
	fixtureTurn(c, remoteRaw, "helper-turn")
	f.Mu.Lock()
	f.Response = func(method string, _ map[string]any) (any, bool) {
		switch method {
		case "thread/queue/add":
			return map[string]any{"queuedSubmission": map[string]any{"id": "qa1"}}, true
		case "thread/queue/list":
			return map[string]any{"data": []any{queuedEntryFixture("qa1", "terminal marker")}}, true
		}
		return nil, false
	}
	f.Mu.Unlock()

	ctx, queued := sessionexec.WithQueuedFlag(sessionexec.WithSendTrace(t.Context(), "cmid-1"))
	pane := "herdr:w1:p7"
	seedLiveAgents(n, map[string]host.Agent{id: {Agent: "codex", PaneID: pane, AgentStatus: proto.StatusWorking}})
	ctx = sessionexec.WithSessionRoute(ctx, proto.SessionRouteRef{Kind: proto.SessionRouteTerminal, ID: sessionexec.TerminalRouteID(pane)})
	if err := n.sender().Send(ctx, id, "terminal marker", nil, inputwire.SendOptions{}); err != nil {
		t.Fatal(err)
	}
	if !*queued {
		t.Fatal("busy app-server queue/add must mark the response queued")
	}
	if adds := f.Sent("thread/queue/add"); len(adds) != 1 || inputText(adds[0]) != "terminal marker" {
		t.Fatalf("expected one queue/add with the marker, got %v", adds)
	}
	// The immediate append in the queue/add success path projects the row at once.
	if got := fixtureQueue(c, id).Queued; len(got) == 0 || got[len(got)-1] != "terminal marker" {
		t.Fatalf("queue/add must warm the projection cache, got %v", got)
	}
	if err := n.sender().Send(ctx, id, "course correction", nil, inputwire.SendOptions{Steer: true}); err != nil || f.Count("turn/steer") != 1 || f.Count("thread/queue/add") != 1 {
		t.Fatalf("terminal steer: %v, requests = %v", err, f.Sent("turn/steer"))
	}
}
