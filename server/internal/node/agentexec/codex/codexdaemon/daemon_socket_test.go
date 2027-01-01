package codexdaemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// codexDaemonHome is a Codex home whose 0.163 control alias points where Codex puts the daemon's socket (nothing is
// there: the test never makes it).
func codexDaemonHome(t *testing.T, home string) {
	t.Helper()
	ctl := filepath.Join(home, ".codex", "app-server-control")
	if err := os.MkdirAll(ctl, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ctl, 0o700); err != nil {
		t.Fatal(err)
	}
	parent, _ := filepath.EvalSymlinks(ctl)
	tmp, _ := filepath.EvalSymlinks("/tmp")
	sum := sha256.Sum256([]byte(filepath.Join(parent, "app-server-control.sock")))
	target := filepath.Join(tmp, "codex-daemon-"+strconv.Itoa(os.Geteuid()), hex.EncodeToString(sum[:]))
	if err := os.Symlink(target, filepath.Join(ctl, "app-server-control.sock")); err != nil {
		t.Fatal(err)
	}
	daemon := filepath.Join(home, ".codex", "app-server-daemon")
	if err := os.MkdirAll(daemon, 0o700); err != nil {
		t.Fatal(err)
	}
}
func danglingCodexNode(t *testing.T) (*Registry, string) {
	t.Helper()
	t.Setenv("CODEX_HOME", "")
	n := remoteTestNode(t)
	codexDaemonHome(t, n.home)
	home := canonicalCodexHome(n.defaultHome(), n.home)
	writeSocketFixture(t, filepath.Join(home, "app-server-daemon", "daemon.pid"), fmt.Sprintf(`{"pid":%d}`, os.Getpid()))
	return n, home
}
func TestCodexDaemonIdleHealingAndReconnect(t *testing.T) {
	n, home := danglingCodexNode(t)
	f, old := connectRemoteFixture(t, n, home, "daemon", remoteRaw)
	n.Configure(proto.CodexConfig{Servers: []proto.CodexServer{old.spec}})
	n.table = fixtureProcesses(func() ([]codexdiscovery.Process, bool) { return nil, false })
	calls, scans := 0, 0
	n.table = fixtureProcesses(func() ([]codexdiscovery.Process, bool) { scans++; return nil, false })
	n.restart = func(ctx context.Context, got string) error {
		calls++
		if got != home {
			t.Fatalf("restart home = %q", got)
		}
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 10*time.Second {
			t.Fatal("unbounded restart")
		}
		// Removing the daemon record models a successful restart; a subsequent CLI can start its replacement.
		return os.Remove(filepath.Join(home, "app-server-daemon", "daemon.pid"))
	}
	if err := n.HealDaemonSocket(context.Background(), home); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || scans != 0 {
		t.Fatalf("restarts=%d discoveries=%d", calls, scans)
	}
	select {
	case <-old.done:
	default:
		t.Fatal("stale remote was retained")
	}
	select {
	case <-n.reconnect:
	default:
		t.Fatal("connection loop was not woken")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan struct{})
	close(ready)
	done := make(chan struct{})
	go func() { defer close(done); n.Run(ctx, ready, time.Second, func() {}) }()
	t.Cleanup(func() { cancel(); <-done })
	waitFor(t, "healed daemon reconnected", func() bool {
		n.mu.Lock()
		c := n.remotes[old.spec.ID]
		n.mu.Unlock()
		if c == nil || c == old {
			return false
		}
		c.mu.Lock()
		ready := c.ready
		c.mu.Unlock()
		return ready
	})
	n.mu.Lock()
	replacement := n.remotes[old.spec.ID]
	n.mu.Unlock()
	t.Cleanup(func() { replacement.close(); replacement.refreshWG.Wait() })
	f.Mu.Lock()
	accepted := f.Accepted
	f.Mu.Unlock()
	if accepted < 2 {
		t.Fatalf("accepted %d connections", accepted)
	}
}

// A session registered while the connections are looked at counts: its hook names neither a home nor a transcript, so
// only the registry says that the turn it reports runs here.
func TestCodexDaemonIdleSeesASessionRegisteredMeanwhile(t *testing.T) {
	n, home := danglingCodexNode(t)
	n.table = fixtureProcesses(func() ([]codexdiscovery.Process, bool) { return nil, true })
	c := &Remote{spec: proto.CodexServer{Home: home}}
	n.remotes["one"] = c
	c.mu.Lock() // the look at the connections waits here
	active := make(chan bool, 1)
	go func() { active <- n.HomeHasActiveTurn(home) }()
	buf := make([]byte, 1<<20)
	waitFor(t, "the look at the connection", func() bool {
		return slices.ContainsFunc(strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n"), func(g string) bool {
			return strings.Contains(g, "(*Remote).Activity") && strings.Contains(g, "sync.(*Mutex).Lock")
		})
	})
	id := n.Register(home, remoteRaw, "")
	n.activity.(*fixtureActivity).hook = id
	c.mu.Unlock()
	if !<-active {
		t.Fatal("the home counts as idle while a turn runs in it")
	}
}
func TestCodexDaemonHealingRateLimitAndFailure(t *testing.T) {
	n, home := danglingCodexNode(t)
	calls := 0
	n.restart = func(context.Context, string) error { calls++; return errors.New("fixture restart failed") }
	for range 3 {
		if err := n.HealDaemonSocket(context.Background(), home); socketCode(err) != "codex_daemon_socket_gone" {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("restart loop: %d attempts", calls)
	}
	alias := filepath.Join(t.TempDir(), "codex-home")
	if err := os.Symlink(home, alias); err != nil {
		t.Fatal(err)
	}
	if err := n.HealDaemonSocket(context.Background(), alias); socketCode(err) != "codex_daemon_socket_gone" || calls != 1 {
		t.Fatalf("home alias bypassed rate limit: %v calls=%d", err, calls)
	}
	n.mu.Lock()
	n.daemonRestarts[home] = time.Now().Add(-RestartInterval - time.Second)
	n.mu.Unlock()
	n.Discover()
	if calls != 2 {
		t.Fatalf("periodic idle recovery attempts = %d", calls)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := n.HealDaemonSocket(ctx, home); socketCode(err) != "codex_daemon_socket_gone" || calls != 2 {
		t.Fatalf("canceled restart: %v calls=%d", err, calls)
	}
}

type fixtureProcesses func() ([]codexdiscovery.Process, bool)

func (f fixtureProcesses) Processes() ([]codexdiscovery.Process, bool) { return f() }
func writeSocketFixture(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}
func socketCode(err error) string {
	var x *rpc.Error
	if errors.As(err, &x) {
		return x.Code
	}
	return ""
}

type fixtureActivity struct {
	r    *Registry
	hook string
}

func (a *fixtureActivity) CodexHookTurnIn(home string) bool {
	src, ok := a.r.Source(a.hook)
	return ok && src.home == home
}
func (a *fixtureActivity) OpenFiles([]codexdiscovery.Process) (map[int][]string, bool) {
	return nil, true
}
func (a *fixtureActivity) RecentRollouts(string) ([]string, bool)   { return nil, true }
func (a *fixtureActivity) OpenRolloutTurn(string, os.FileInfo) bool { return false }
func (a *fixtureActivity) DaemonCLI() string                        { return "" }
func (sessionFacts) CodexHomeListBudget() time.Duration             { return time.Second }
func (sessionFacts) CodexHomeReadable(string, time.Time) bool       { return true }
func (sessionFacts) IndexCodexHome(string, time.Time) bool          { return true }
func (sessionFacts) PruneCodexHooks(time.Time)                      {}
func (sessionFacts) EnsureCodexHooks([]string)                      {}
func (sessionFacts) CodexClaims() func(proto.CodexServer) string {
	return func(proto.CodexServer) string { return "" }
}
func (sessionFacts) OtherTranscripts() []string         { return nil }
func (sessionFacts) ProcessStart(int) string            { return "" }
func (sessionFacts) ProbeDir(string) bool               { return false }
func (sessionFacts) KeepThread(string, string) bool     { return true }
func (sessionFacts) ObservedPane(pane, _ string) string { return pane }
func (sessionFacts) SessionBlocked(string) bool         { return false }

func TestCodexDaemonHealingRefusesActiveTurns(t *testing.T) {
	for _, kind := range []string{"turn id", "working", "starting", "pending ask", "other home"} {
		t.Run(kind, func(t *testing.T) {
			n, home := danglingCodexNode(t)
			activeHome := home
			if kind == "other home" {
				activeHome = t.TempDir()
			}
			n.Register(activeHome, remoteRaw, "")
			calls := 0
			n.restart = func(context.Context, string) error { calls++; return errors.New("fixture failure") }
			switch kind {
			case "pending ask":
				n.remotes["active"] = &Remote{spec: proto.CodexServer{Home: home}, asks: map[string]*remoteAsk{"ask": {}}}
			case "turn id", "working", "starting", "other home":
				thread := Thread{id: remoteRaw}
				if kind == "working" {
					thread.status = proto.StatusWorking
				} else if kind == "starting" {
					thread.startingPersonaTurn = true
				} else {
					thread.turn = "turn-1"
				}
				n.remotes["active"] = &Remote{spec: proto.CodexServer{Home: activeHome}, threads: map[string]Thread{remoteRaw: thread}}
			}
			if err := n.HealDaemonSocket(context.Background(), home); socketCode(err) != "codex_daemon_socket_gone" {
				t.Fatalf("refusal = %v", err)
			}
			want := 0
			if kind == "other home" {
				want = 1
			}
			if calls != want {
				t.Fatalf("restart calls = %d, want %d", calls, want)
			}
		})
	}
}
