package node

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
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

// A computer whose herdr is not running has no terminals and can say it is idle. herdr gives the same answer when only
// its socket file is gone: then a claude still runs in one of its panes, and the computer cannot say so.
func TestSwitchIdleWithoutAHerdrServer(t *testing.T) {
	for _, tc := range []struct {
		name, claude string // what Claude Code's own record says of a claude; "" is no claude
		pane         string // the herdr pane its environment names
		idle         bool
	}{
		{"nothing runs", "", "", true},
		{"a claude at work in its pane", "busy", "w1:p1", false},
		{"a claude waiting in its pane", "waiting", "w1:p1", false},
		{"a claude at rest in its pane", "idle", "w1:p1", false},
		{"a claude at rest in a terminal of the user's", "idle", "", true},
		{"a claude at work in a terminal of the user's", "busy", "", false}, // the session list says so
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, _, cwd := codexHistoryNode(t)
			n.hosts = host.NewRegistry(&inventoryHost{bareHost: bareHost{kind: host.Herdr},
				snapshotErr: host.ErrNotRunning, listErr: host.ErrNotRunning})
			n.stateReady = make(chan struct{})
			close(n.stateReady)
			n.runtimes = newRuntimeRegistry()
			n.eng.botmuxSaid.Store(true)
			n.resetSignals()
			if tc.claude != "" {
				pid := os.Getpid()
				writeTranscript(t, n.home, cwd, sidA, time.Now(), `{"type":"custom-title","customTitle":"x"}`)
				dir := mkdir(t, filepath.Join(n.home, ".claude", "sessions"))
				writeFile(t, filepath.Join(dir, fmt.Sprintf("%d.json", pid)), fmt.Sprintf(
					`{"pid":%d,"sessionId":%q,"cwd":%q,"entrypoint":"cli","kind":"interactive","status":%q,"statusUpdatedAt":%d}`,
					pid, sidA, cwd, tc.claude, time.Now().UnixMilli()))
				n.hostAgents = map[string][]host.Agent{host.Herdr: {claudeIn("w1:p1", sidA, proto.StatusIdle)}} // as herdr last said
			}
			if tc.pane != "" {
				paneEnvOfPID = func(int) map[string]string { return map[string]string{nodeclient.HerdrPaneEnv: tc.pane} } // herdrNode puts it back
			}
			if got := n.verifySwitchIdle(t.Context()); got != tc.idle {
				t.Fatalf("idle = %t, want %t", got, tc.idle)
			}
		})
	}
}
