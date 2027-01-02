package node

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/scan"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/runtimepkg"
)

func updateInventoryFixture(t *testing.T) (*Node, nodeclient.UpdateInventoryTarget) {
	t.Helper()
	n := remoteTestNode(t)
	n.machineID, n.uid = "fixture-machine", "fixture-uid"
	n.stateReady = make(chan struct{})
	close(n.stateReady)
	n.runtimes = newRuntimeDir()
	n.configured()
	n.eng.botmux.Choose(false, false)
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
		"starting":         func(n *Node) { _, _ = n.sessionLaunch.Track(proto.Session{SessionID: "s"}) },
		"runtime":          func(n *Node) { n.runtimes.Open(runtimeowner.OpenConn{}) },
		"no runtimes":      func(n *Node) { n.runtimes = nil },
		"no hosts":         func(n *Node) { n.hosts = nil },
		"host choice":      func(n *Node) { n.eng.botmux = scan.BotmuxChoice{} },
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
	host.EnableAutoCompanions()
	n.runtimeHost = host
	n.runtimes = host.Directory()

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
	if connCount := n.runtimes.ConnCount(); connCount != 1 {
		t.Fatalf("expected 1 open update-only conn in registry, got %d", connCount)
	}
	out, err := doctor.CollectUpdateInventory(ctx, inventoryOwners{n}, target, emptyUpdateCensus)
	if err != nil || !out.Complete {
		t.Fatalf("update-only external agy connection blocked update inventory: %+v %v", out, err)
	}

	// Unregistered non-update-only connections (pre-hello) and ready connections still fail closed.
	preHello := n.runtimes.Open(runtimeowner.OpenConn{})
	if out, err := doctor.CollectUpdateInventory(ctx, inventoryOwners{n}, target, emptyUpdateCensus); err == nil || out.Complete {
		t.Fatalf("pre-hello connection alongside update-only conn became complete: %+v", out)
	}
	n.runtimes.Remove(preHello)
	readyUpdateOnly := linkRuntime(t, n.runtimes, nil, 0, runtimewire.Hello{Runtime: "ready-update-only"})
	if n.runtimes.GrantUpdateOnly(readyUpdateOnly, runtimewire.Hello{Runtime: "ready-update-only", Package: &runtimewire.HelloPackage{Name: agyPackage}}) {
		t.Fatal("ready connection accepted grantUpdateOnly")
	}
	if out, err := doctor.CollectUpdateInventory(ctx, inventoryOwners{n}, target, emptyUpdateCensus); err == nil || out.Complete {
		t.Fatalf("ready connection with updateOnly flag became complete: %+v", out)
	}
	n.runtimes.Remove(readyUpdateOnly)

	// Once the companion restarts on the matching hash and registers, the fail-closed gate applies again.
	_ = extConn.Close()
	waitFor(t, "update-only conn removed", func() bool {
		return n.runtimes.ConnCount() == 0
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
