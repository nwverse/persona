package node

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/runtimepkg"
)

func updateInventoryFixture(t *testing.T) (*Node, nodeclient.UpdateInventoryTarget) {
	t.Helper()
	n := remoteTestNode(t)
	n.machineID, n.uid = "fixture-machine", "fixture-uid"
	n.stateReady = make(chan struct{})
	close(n.stateReady)
	n.runtimes = newRuntimeRegistry()
	n.configured()
	off := false
	n.eng.botmux = &off
	n.hosts = host.NewRegistry(&inventoryHost{bareHost: bareHost{kind: host.Herdr}})
	return n, nodeclient.UpdateInventoryTarget{Manager: "m-fixture", Main: remoteRaw, Machine: n.machineID, MachineUID: n.uid, AuthorityRevision: strings.Repeat("a", 64)}
}
func emptyUpdateCensus(context.Context) ([]doctor.UpdateProcess, error) {
	return []doctor.UpdateProcess{}, nil
}

// Each owner's answer reaches the read from this node's own state; what the answers mean is machineops/doctor's.
func TestUpdateInventoryReadsThisNodesOwners(t *testing.T) {
	for name, change := range map[string]func(n *Node){
		"":                 func(*Node) {},
		"another machine":  func(n *Node) { n.machineID = "foreign" },
		"no uid":           func(n *Node) { n.uid = "" },
		"state loading":    func(n *Node) { n.state.BeginLoad() },
		"state never came": func(n *Node) { n.stateReady = make(chan struct{}) },
		"scoped":           func(n *Node) { n.sessionScope = &nodeSessionScope{} },
		"starting":         func(n *Node) { n.starts.m = map[string]*startRec{"s": {}} },
		"runtime":          func(n *Node) { n.runtimes.conns = map[int]*runtimeConn{1: {}} },
		"no runtimes":      func(n *Node) { n.runtimes = nil },
		"no hosts":         func(n *Node) { n.hosts = nil },
		"host choice":      func(n *Node) { n.eng.botmux = nil },
		"host fails": func(n *Node) {
			n.hosts = host.NewRegistry(&inventoryHost{bareHost: bareHost{kind: host.Herdr}, snapshotErr: errors.New("unavailable")})
		},
		"no codex registry": func(n *Node) { n.codexPool = nil },
	} {
		t.Run(name, func(t *testing.T) {
			n, target := updateInventoryFixture(t)
			sessions := len(n.state.SessionIDs())
			change(n)
			out, err := doctor.CollectUpdateInventory(context.Background(), inventoryOwners{n}, target, emptyUpdateCensus)
			if complete := name == ""; out.Complete != complete || (err == nil) != complete {
				t.Fatalf("%+v %v", out, err)
			}
			if len(n.state.SessionIDs()) != sessions {
				t.Fatal("read created persisted state")
			}
		})
	}
}

func TestUpdateInventoryProducerIncludesStartingAssistantKeysAndSpare(t *testing.T) {
	for _, name := range []string{"key", "spare", "resident"} {
		t.Run(name, func(t *testing.T) {
			n, target := updateInventoryFixture(t)
			p := testProc(agentexec.ProcessStart{Cmd: &exec.Cmd{Process: &os.Process{Pid: 123}}})
			switch name {
			case "key":
				n.processes.Register("", "key", p)
			case "spare":
				n.processes.KeepSpare(p)
			case "resident":
				p.Lives()
				defer p.Gone()
			}
			out, err := doctor.CollectUpdateInventory(context.Background(), inventoryOwners{n}, target, emptyUpdateCensus)
			if err == nil || out.Complete {
				t.Fatal("starting/unobservable process omitted from complete inventory")
			}
		})
	}
}

func TestUpdateInventoryExemptsUpdateOnlyExternalAgyConnections(t *testing.T) {
	dir := t.TempDir()
	writeAgy(t, filepath.Join(dir, agyPackage, "antigravity", "package.json"), `{"type":"module","version":"0.2.0"}`)
	t.Setenv(runtimepkg.OverrideEnv, dir)
	pkg, err := runtimepkg.Load(agyPackage)
	if err != nil || pkg == nil {
		t.Fatalf("load builtin: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	n, target := updateInventoryFixture(t)
	host := testRuntimeHost(t, "test-v2", "runtime.sock")
	host.autoCompanions = true
	n.runtimeHost = host
	n.runtimes = host.reg

	// An outdated self-updatable external agy companion stays connected in update-only mode
	// while downloading and installing its package; it owns no sessions and must not fail the gate.
	extPeer, extConn := dialAgyPeer(t, ctx, host)
	if err := extPeer.Call(ctx, "runtime.hello", map[string]any{
		"runtime":  agyRuntimeID,
		"instance": "ext-old",
		"package":  map[string]any{"name": agyPackage, "hash": "old-hash"},
	}, nil); err != nil {
		t.Fatalf("update-only hello: %v", err)
	}
	if err := extPeer.Call(ctx, "runtime.package", map[string]any{"name": agyPackage}, nil); err != nil {
		t.Fatalf("update-only runtime.package: %v", err)
	}
	n.runtimes.mu.Lock()
	connCount := len(n.runtimes.conns)
	n.runtimes.mu.Unlock()
	if connCount != 1 {
		t.Fatalf("expected 1 open update-only conn in registry, got %d", connCount)
	}
	out, err := doctor.CollectUpdateInventory(ctx, inventoryOwners{n}, target, emptyUpdateCensus)
	if err != nil || !out.Complete {
		t.Fatalf("update-only external agy connection blocked update inventory: %+v %v", out, err)
	}

	// Unregistered non-update-only connections (pre-hello) and ready connections still fail closed.
	n.runtimes.mu.Lock()
	n.runtimes.conns[1<<20] = &runtimeConn{}
	n.runtimes.mu.Unlock()
	if out, err := doctor.CollectUpdateInventory(ctx, inventoryOwners{n}, target, emptyUpdateCensus); err == nil || out.Complete {
		t.Fatalf("pre-hello connection alongside update-only conn became complete: %+v", out)
	}
	n.runtimes.mu.Lock()
	n.runtimes.conns[1<<20] = &runtimeConn{ready: true, updateOnly: true}
	n.runtimes.mu.Unlock()
	if out, err := doctor.CollectUpdateInventory(ctx, inventoryOwners{n}, target, emptyUpdateCensus); err == nil || out.Complete {
		t.Fatalf("ready connection with updateOnly flag became complete: %+v", out)
	}
	n.runtimes.mu.Lock()
	delete(n.runtimes.conns, 1<<20)
	n.runtimes.mu.Unlock()

	// Once the companion restarts on the matching hash and registers, the fail-closed gate applies again.
	_ = extConn.Close()
	waitFor(t, "update-only conn removed", func() bool {
		n.runtimes.mu.Lock()
		defer n.runtimes.mu.Unlock()
		return len(n.runtimes.conns) == 0
	})
	matchedPeer, _ := dialAgyPeer(t, ctx, host)
	if err := matchedPeer.Call(ctx, "runtime.hello", map[string]any{
		"runtime":        agyRuntimeID,
		"instance":       "ext-new",
		"companion_hash": pkg.Hash,
		"package":        map[string]any{"name": agyPackage, "hash": pkg.Hash},
	}, nil); err != nil {
		t.Fatalf("matching external hello: %v", err)
	}
	if out, err := doctor.CollectUpdateInventory(ctx, inventoryOwners{n}, target, emptyUpdateCensus); err == nil || out.Complete {
		t.Fatalf("registered external agy companion became complete: %+v", out)
	}
}
