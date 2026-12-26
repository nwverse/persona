package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSwitchRejectsMissingAuthorityAndUnlistedRuntime(t *testing.T) {
	n := new(Node)
	if n.verifySwitchIdle(t.Context()) {
		t.Fatal("missing sources declared idle")
	}
	b := &runtimeRegistry{conns: map[int]*runtimeConn{1: {ready: true}}}
	if b.switchPeers() != nil {
		t.Fatal("unlisted runtime declared idle")
	}
	b.conns = nil
	turn := &agy.WorkTurn{InFlight: 1}
	b.agyWork = map[string]*agy.WorkTurn{"conversation": turn}
	if b.switchPeers() != nil {
		t.Fatal("unlisted AGY turn did not block")
	}
	turn.InFlight = 0
	turn.Active = true
	if b.switchPeers() != nil {
		t.Fatal("settling AGY turn did not block")
	}
	turn.Active = false
	if b.switchPeers() == nil {
		t.Fatal("settled turn still blocking")
	}
}

func TestSwitchIgnoresOnlyQuiescentPackageOnlyConnections(t *testing.T) {
	c := newPipeRuntimeConn(t, nil)
	b := &runtimeRegistry{conns: map[int]*runtimeConn{1: c}}
	c.updateOnly = true
	if p := b.switchPeers(); p == nil || len(p) != 0 {
		t.Fatal("package-only companion required a list")
	}
	c.updateOnly = false
	c.ready, c.sessionsListed = true, true
	if b.switchPeers() != nil {
		t.Fatal("unannounced probe allowed")
	}
	c.hello.Caps.CheckIdle = true
	if p := b.switchPeers(); len(p) != 1 || p[c] != c.peer {
		t.Fatal("ready peer omitted")
	}
}

// agentsHost is a terminal host with the agents given, or an error for its answer.
type agentsHost struct {
	inventoryHost
	agents []host.Agent
}

func (h *agentsHost) Snapshot(context.Context) (*host.Layout, error) {
	return &host.Layout{Agents: h.agents, Panes: h.agents}, h.snapshotErr
}

func (h *agentsHost) SnapshotForUpdate(ctx context.Context) (*host.Layout, error) {
	return h.Snapshot(ctx)
}

func noHerdrServer() *agentsHost {
	err := host.Mark(errors.New("server_not_running"), classic.ErrNoServer)
	return &agentsHost{inventoryHost: inventoryHost{bareHost: bareHost{kind: host.Herdr}, snapshotErr: err, listErr: err}}
}

// idleCheckNode is a node with nothing going on and the terminal hosts hs.
func idleCheckNode(t *testing.T, hs ...host.Host) (n *Node, cwd string) {
	t.Helper()
	n, _, cwd = codexHistoryNode(t)
	n.hosts = host.NewRegistry(hs...)
	n.stateReady = make(chan struct{})
	close(n.stateReady)
	n.runtimes = newRuntimeRegistry()
	n.eng.botmuxSaid.Store(true)
	n.resetSignals()
	return n, cwd
}

// A computer whose herdr is not running has no herdr terminals and can say it is idle. herdr gives the same answer when
// only its socket file is gone: then a claude still runs in one of its panes, and the computer cannot say so. Work in
// any other terminal counts as ever.
func TestSwitchIdleWithoutAHerdrServer(t *testing.T) {
	inPane := map[string]string{nodeclient.HerdrPaneEnv: "w1:p1"}
	inTmux := map[string]string{tmuxEnv: "/tmp/tmux-501/default,1,0"}
	in := func(kind, pane, status string) *agentsHost {
		return &agentsHost{inventoryHost: inventoryHost{bareHost: bareHost{kind: kind}}, agents: []host.Agent{claudeIn(pane, sidB, status)}}
	}
	for _, tc := range []struct {
		name   string
		claude string            // what Claude Code's own record says of a claude process; "" is no such process
		env    map[string]string // the terminal its environment names
		other  *agentsHost       // the computer's other terminal host
		idle   bool
	}{
		{name: "nothing runs", idle: true},
		{name: "a claude at work in its pane", claude: "busy", env: inPane},
		{name: "a claude waiting in its pane", claude: "waiting", env: inPane},
		{name: "a claude at rest in its pane", claude: "idle", env: inPane},
		{name: "a claude at rest in a terminal of the user's", claude: "idle", idle: true},
		{name: "a claude at work in a terminal of the user's", claude: "busy"},
		{name: "a claude at work in tmux", claude: "busy", env: inTmux},
		{name: "a claude waiting in tmux", claude: "waiting", env: inTmux},
		{name: "an agent at rest in herdr-core", other: in(host.HerdrCore, "herdr-core:t1", proto.StatusIdle), idle: true},
		{name: "an agent at work in herdr-core", other: in(host.HerdrCore, "herdr-core:t1", proto.StatusWorking)},
		{name: "an agent waiting in herdr-core", other: in(host.HerdrCore, "herdr-core:t1", proto.StatusBlocked)},
		{name: "an agent at rest in Orca", other: in(host.Orca, orcaPane, proto.StatusIdle), idle: true},
		{name: "an agent at work in Orca", other: in(host.Orca, orcaPane, proto.StatusWorking)},
		{name: "an agent waiting in Orca", other: in(host.Orca, orcaPane, proto.StatusBlocked)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hs := []host.Host{noHerdrServer()}
			if tc.other != nil {
				hs = append(hs, tc.other)
			}
			n, cwd := idleCheckNode(t, hs...)
			if tc.claude != "" {
				pid := os.Getpid()
				writeTranscript(t, n.home, cwd, sidA, time.Now(), `{"type":"custom-title","customTitle":"x"}`)
				dir := mkdir(t, filepath.Join(n.home, ".claude", "sessions"))
				writeFile(t, filepath.Join(dir, fmt.Sprintf("%d.json", pid)), fmt.Sprintf(
					`{"pid":%d,"sessionId":%q,"cwd":%q,"entrypoint":"cli","kind":"interactive","status":%q,"statusUpdatedAt":%d}`,
					pid, sidA, cwd, tc.claude, time.Now().UnixMilli()))
				n.hostAgents = map[string][]host.Agent{host.Herdr: {claudeIn("w1:p1", sidA, proto.StatusIdle)}} // as herdr last said
			}
			paneEnvOfPID = func(int) map[string]string { return tc.env } // herdrNode puts it back
			if got := n.verifySwitchIdle(t.Context()); got != tc.idle {
				t.Fatalf("idle = %t, want %t", got, tc.idle)
			}
		})
	}
}

// What cleans up after a session (workspaces, stopped launches, stopped transcripts) keeps refusing while herdr does
// not run: a wrong "no terminals" there would delete files somebody still works on.
func TestNoHerdrServerIsNoEvidenceForCleanUp(t *testing.T) {
	n, cwd := idleCheckNode(t, noHerdrServer())
	if !n.verifySwitchIdle(t.Context()) {
		t.Fatal("the idle check does not take it for no terminals")
	}
	if err := n.refreshHostInventory(t.Context(), true); !errors.Is(err, classic.ErrNoServer) || errors.Is(err, host.ErrNotRunning) {
		t.Fatalf("the strict inventory: %v, want it refused with classic.ErrNoServer", err)
	}
	if n.workspaceLaunchStopped(t.Context(), cwd, sidA, true) {
		t.Fatal("a launch was called stopped")
	}
	if err := (localWorkspaceHost{n}).Refresh(t.Context()); err == nil {
		t.Fatal("a workspace removal went on")
	}
}
