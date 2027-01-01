//go:build !node_shard || node_codex

package node

import (
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/rpc"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/nwverse/persona/server/internal/node/codexapptest"
	"github.com/nwverse/persona/server/internal/proto"
)

// Every connection is a new Node with an empty Codex registry; the hub hands it the inventory it keeps for the
// computer (the homes, the app-servers, the threads the user joined) in node.configure. The engine is settled before
// that (engine.use is the first call of the manager's handshake), and a report then would have the hub store the empty
// registry over what it kept. The node's reports wait for node.configure's codex, and the first one after it carries
// the hub's inventory with what the node found meanwhile.
func TestCodexInventoryReportWaitsForTheHubsInventory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, home := testNode(t)
		resetCodexPool(n)
		setProcesses(n, func() []codexdiscovery.Process { return nil })

		n.logger = log.New(io.Discard, "", 0)
		n.transcriptMetaCache.ClearMetaAndScans()
		n.dir = filepath.Join(home, ".persona")
		reports := make(chan proto.CodexConfig, 64)
		fixtureReport(n, func(c proto.CodexConfig) { reports <- c })
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); n.codexPool.Run(ctx, n.readyCh(), configWait, n.notifySessions) }()
		defer func() { cancel(); <-done }()

		n.configured() // engine.use's handler ends with this (node.go "engine.use")
		synctest.Wait()
		select {
		case c := <-reports:
			t.Fatalf("the node reported its Codex inventory before node.configure handed it the hub's: homes=%v joined=%v servers=%v",
				c.Homes, c.Joined, c.Servers)
		default:
		}

		// The manager's node.configure with what the hub kept (devices.connected).
		thread := "c0de-11111111222222223333333344444444"
		work := filepath.Join(home, ".codex-work")
		kept := proto.CodexConfig{Homes: []string{work}, Joined: map[string]string{thread: "one"}}
		if _, err := request(t, n, "node.configure", map[string]any{"machine_id": "box", "codex": kept}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		var first proto.CodexConfig
		select {
		case first = <-reports:
		default:
			t.Fatal("no Codex inventory reported after node.configure handed the hub's")
		}
		if first.Joined[thread] != "one" || len(first.Homes) < 2 {
			t.Fatalf("the first report lost what the hub kept: homes=%v joined=%v", first.Homes, first.Joined)
		}
	})
}

func TestCodexDirsBlockedSkipsDiscoveryHooksSQLiteAndListing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	clearPersonaHome(t)
	t.Setenv("CODEX_HOME", "")
	defaultCodex := filepath.Join(home, ".codex")
	ephemeral := filepath.Join(home, "multica_workspaces_abc", "ws1", "issue-42", "codex-home")
	workCodex := filepath.Join(home, ".codex-work")
	ephemeralThread := "11111111-1111-4111-8111-111111111111"
	workThread := "22222222-2222-4222-8222-222222222222"
	ephemeralRollout, workRollout := codexapptest.SeedDirectoryScan(t, defaultCodex, ephemeral, workCodex, ephemeralThread, workThread)

	t.Setenv("PERSONA_NODE_E2E_ALLOW_TEMP_CODEX_HOMES", "1")
	n, err := New("test")
	if err != nil {
		t.Fatal(err)
	}
	n.bin = "/usr/local/bin/personad"
	setProcesses(n, func() []codexdiscovery.Process {
		return []codexdiscovery.Process{
			{PID: 101, Home: ephemeral, Endpoint: "unix://" + filepath.Join(ephemeral, "srv.sock")},
			{PID: 102, Home: workCodex},
		}
	})

	var reported []proto.CodexConfig
	fixtureReport(n, func(cfg proto.CodexConfig) { reported = append(reported, cfg) })
	n.codexPool.Handed()

	// Block ephemeral workspaces and explicitly try to block ~/.codex (default must remain immune).
	n.codexPool.SetBlockedDirs([]string{"~/multica_workspaces_*/**/codex-home", "~/.codex"})
	n.codexPool.Configure(proto.CodexConfig{
		Homes: []string{ephemeral, workCodex},
		Servers: []proto.CodexServer{
			{ID: "srv-eph", Home: ephemeral, Endpoint: "unix://" + filepath.Join(ephemeral, "srv.sock")},
		},
	})

	// 1. configureCodex drops blocked homes/servers while keeping default and unblocked homes.
	inv := n.codexPool.Inventory()
	canonDefault := canonicalCodexHome(defaultCodex, home)
	canonEphemeral := canonicalCodexHome(ephemeral, home)
	canonWork := canonicalCodexHome(workCodex, home)
	if slices.Contains(inv.Homes, canonEphemeral) {
		t.Fatalf("blocked ephemeral home retained in inventory: %v", inv.Homes)
	}
	if !slices.Contains(inv.Homes, canonDefault) || !slices.Contains(inv.Homes, canonWork) {
		t.Fatalf("default or work home missing from inventory: %v", inv.Homes)
	}
	if len(inv.Servers) != 0 {
		t.Fatalf("blocked server retained: %+v", inv.Servers)
	}

	// 2. discoverCodex never adds blocked ephemeral home/server to inventory.
	n.codexPool.Discover()
	inv = n.codexPool.Inventory()
	if slices.Contains(inv.Homes, canonEphemeral) || len(inv.Servers) != 0 {
		t.Fatalf("discoverCodex admitted blocked home or server: %+v", inv)
	}
	for _, cfg := range reported {
		if slices.Contains(cfg.Homes, canonEphemeral) {
			t.Fatalf("reported blocked home to hub: %+v", cfg.Homes)
		}
	}

	// 3. EnsureCodexHooks never writes hooks.json inside a blocked home.
	n.EnsureCodexHooks([]string{canonDefault, canonEphemeral, canonWork})
	if _, err := os.Stat(filepath.Join(ephemeral, "hooks.json")); err == nil {
		t.Fatal("EnsureCodexHooks wrote hooks.json into blocked ephemeral home")
	}
	if _, err := os.Stat(filepath.Join(defaultCodex, "hooks.json")); err != nil {
		t.Fatalf("EnsureCodexHooks skipped default home: %v", err)
	}

	// 4. Registering and listing sessions never touches the blocked home or its queue_*.sqlite.
	if id := n.codexPool.Register(ephemeral, ephemeralThread, ephemeralRollout); id != "" {
		t.Fatalf("registerCodex registered blocked thread %q", id)
	}
	workID := n.codexPool.Register(workCodex, workThread, workRollout)
	if workID == "" {
		t.Fatal("registerCodex failed for unblocked work home")
	}
	rows := n.codexSessions(map[string]bool{})
	if len(rows) != 1 || rows[0].SessionID != workID {
		t.Fatalf("codexSessions = %+v, want only %q", rows, workID)
	}
	if codexNativeQueueCache.Has(ephemeral) || codexNativeQueueCache.Has(canonEphemeral) {
		t.Fatal("read the queue inside a blocked home")
	}

	// 5. listCodexDirs reports default (never blocked), unblocked work home, and blocked running ephemeral home (Sessions: 0).
	listed := n.codexPool.Directories()
	byPath := map[string]proto.CodexDir{}
	for _, d := range listed {
		byPath[d.Path] = d
	}
	if d := byPath[canonDefault]; !d.Default || d.Blocked {
		t.Fatalf("default dir entry = %+v", d)
	}
	if d := byPath[canonWork]; d.Blocked || d.Running != 1 || d.Sessions != 1 {
		t.Fatalf("work dir entry = %+v", d)
	}
	if d := byPath[canonEphemeral]; !d.Blocked || d.Running != 1 || d.Sessions != 0 {
		t.Fatalf("blocked ephemeral dir entry = %+v", d)
	}

	// 6. Blocking an already-active home immediately prunes it, its threads, and its sessions;
	// lifting the last pattern ([]string{}) allows re-discovery.
	n.codexPool.SetBlockedDirs([]string{"~/multica_workspaces_*/**/codex-home", "~/.codex-work"})
	if inv := n.codexPool.Inventory(); slices.Contains(inv.Homes, canonWork) {
		t.Fatalf("newly blocked work home was not pruned: %v", inv.Homes)
	}
	if rows := n.codexSessions(map[string]bool{}); len(rows) != 0 {
		t.Fatalf("sessions from newly blocked home still listed: %+v", rows)
	}
	n.codexPool.SetBlockedDirs([]string{})
	n.codexPool.Discover()
	if inv := n.codexPool.Inventory(); !slices.Contains(inv.Homes, canonWork) || !slices.Contains(inv.Homes, canonEphemeral) {
		t.Fatalf("unblocked homes not rediscovered: %v", inv.Homes)
	}
}

func TestNodeConfigureCodexDirsBlockedAndListRPC(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	clearPersonaHome(t)
	t.Setenv("CODEX_HOME", "")
	claudeWork := filepath.Join(home, ".claude-work")
	ephemeral := filepath.Join(home, "multica_workspaces_x", "codex-home")
	if err := os.MkdirAll(claudeWork, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ephemeral, 0o755); err != nil {
		t.Fatal(err)
	}
	n, err := New("test")
	if err != nil {
		t.Fatal(err)
	}
	n.allowTempCodexHomes = true
	testSetKnown(n, []string{claudeWork})

	// Initial configure with both codex_dirs_blocked and codex filters the blocked home before storing it.
	raw, _ := json.Marshal(map[string]any{
		"codex_dirs_blocked": []string{"~/multica_workspaces_*/**/codex-home"},
		"codex":              proto.CodexConfig{Homes: []string{ephemeral}},
	})
	if _, err := n.handle(context.Background(), "node.configure", raw); err != nil {
		t.Fatalf("node.configure: %v", err)
	}
	if slices.Contains(n.codexPool.Inventory().Homes, canonicalCodexHome(ephemeral, home)) {
		t.Fatal("blocked codex home survived node.configure")
	}
	// Partial update with codex_dirs_blocked must preserve known Claude config dirs.
	if !slices.Contains(n.claudeDirsOwner().ConfigDirs(), claudeWork) {
		t.Fatalf("partial codex_dirs_blocked configure wiped claude_dirs: %v", n.claudeDirsOwner().ConfigDirs())
	}
	res, err := n.handle(context.Background(), "codex.dirs.list", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("codex.dirs.list: %v", err)
	}
	if m, ok := res.(map[string]any); !ok || m["dirs"] == nil {
		t.Fatalf("unexpected codex.dirs.list result: %#v", res)
	}
}

// Blocking a home sends the pruned inventory to the hub at once: the copy the hub keeps (hub/codex_inventory.go) loses
// the home on that report, not at the inventory's next change. The same patterns again send nothing.
func TestBlockingCodexDirsReportsTheInventoryAtOnce(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	clearPersonaHome(t)
	t.Setenv("CODEX_HOME", "")
	ephemeral := filepath.Join(home, "multica_workspaces_abc", "ws1", "issue-42", "codex-home")
	workCodex := filepath.Join(home, ".codex-work")
	t.Setenv("PERSONA_NODE_E2E_ALLOW_TEMP_CODEX_HOMES", "1")
	n, err := New("test")
	if err != nil {
		t.Fatal(err)
	}
	setProcesses(n, func() []codexdiscovery.Process { return nil })
	var reported []proto.CodexConfig
	fixtureReport(n, func(cfg proto.CodexConfig) { reported = append(reported, cfg) })
	n.codexPool.Handed()
	n.codexPool.Configure(proto.CodexConfig{
		Homes:   []string{ephemeral, workCodex},
		Servers: []proto.CodexServer{{ID: "srv-eph", Home: ephemeral, Endpoint: "unix://" + filepath.Join(ephemeral, "srv.sock")}},
	})
	canonEphemeral, canonWork := canonicalCodexHome(ephemeral, home), canonicalCodexHome(workCodex, home)
	if inv := n.codexPool.Inventory(); !slices.Contains(inv.Homes, canonEphemeral) || len(inv.Servers) != 1 {
		t.Fatalf("inventory before blocking = %+v, want the ephemeral home and its server", inv)
	}

	reported = nil
	patterns := []string{"~/multica_workspaces_*/**/codex-home"}
	n.codexPool.SetBlockedDirs(patterns)
	if len(reported) != 1 {
		t.Fatalf("reports after blocking = %d, want 1 at once", len(reported))
	}
	if got := reported[0]; slices.Contains(got.Homes, canonEphemeral) || len(got.Servers) != 0 || !slices.Contains(got.Homes, canonWork) {
		t.Fatalf("report after blocking = %+v, want the work home without the blocked one and its server", got)
	}

	reported = nil
	n.codexPool.SetBlockedDirs(patterns)
	if len(reported) != 0 {
		t.Fatalf("the same patterns again reported %d times", len(reported))
	}
}

type inventoryWriter func(proto.CodexConfig)

func (w inventoryWriter) Write(p []byte) (int, error) {
	var msg struct{ Params proto.CodexConfig }
	if json.Unmarshal(p, &msg) == nil {
		w(msg.Params)
	}
	return len(p), nil
}
func fixtureReport(n *Node, w inventoryWriter) {
	n.codexPool.Connect(rpc.New("inventory", w), n.state, n.execution())
}
