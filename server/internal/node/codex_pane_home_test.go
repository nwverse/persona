//go:build !node_shard || node_codex

package node

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestHerdrWaitsForPaneHomeForDuplicateThreadOrTitle(t *testing.T) {
	n := remoteTestNode(t)
	otherRoot := t.TempDir()
	other := canonicalCodexHome(filepath.Join(otherRoot, ".codex"), n.home)
	n.codexPool.Configure(proto.CodexConfig{Homes: []string{other}})
	for _, root := range []string{n.home, otherRoot} {
		writeThread(t, root, remoteRaw, n.home, "same UUID in two homes")
		home := canonicalCodexHome(filepath.Join(root, ".codex"), n.home)
		n.codexPool.Register(home, remoteRaw, codexhistory.RolloutPath(home, remoteRaw))
		if err := os.WriteFile(filepath.Join(home, "session_index.jsonl"), []byte(`{"id":"`+remoteRaw+`","thread_name":"Same title"}`+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	a := host.Agent{Agent: "codex", PaneID: "w1:p1", Cwd: n.home, AgentStatus: proto.StatusIdle, Title: "Same title | Work"}
	for _, reported := range []*host.AgentSession{nil, {Kind: "id", Value: remoteRaw}} {
		a.AgentSession = reported
		n.setAgentsAt([]host.Agent{a}, 0, nil)
		if n.panes.View().AgentCount() != 0 {
			t.Fatal("ambiguous title or raw UUID acquired a live owner")
		}
	}
	n.codexPool.BindPane(a.PaneID, other)
	n.setAgentsAt([]host.Agent{a}, 0, nil)
	if _, ok := n.agent(codexhome.SourceID(other, remoteRaw, n.codexPool.Inventory().LegacyHome)); !ok {
		t.Fatal("process evidence did not recover the alternate pane")
	}
}

func TestHerdrRecognizesArchivedThreadInObservedHome(t *testing.T) {
	n := remoteTestNode(t)
	root := t.TempDir()
	home := canonicalCodexHome(filepath.Join(root, ".codex"), n.home)
	writeThread(t, root, remoteRaw, n.home, "archived")
	path := codexhistory.RolloutPath(home, remoteRaw)
	archive := filepath.Join(home, "archived_sessions", filepath.Base(path))
	if err := os.MkdirAll(filepath.Dir(archive), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, archive); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-40 * 24 * time.Hour)
	if err := os.Chtimes(archive, old, old); err != nil {
		t.Fatal(err)
	}
	a := host.Agent{Agent: "codex", PaneID: "w1:p1", Cwd: n.home, AgentStatus: proto.StatusIdle, AgentSession: &host.AgentSession{Kind: "id", Value: remoteRaw}}
	n.codexPool.Configure(proto.CodexConfig{Homes: []string{home}})
	n.codexPool.BindPane(a.PaneID, home)
	n.setAgentsAt([]host.Agent{a}, 0, nil)
	id := codexhome.SourceID(home, remoteRaw, n.codexPool.Inventory().LegacyHome)
	if s, ok := n.codexPool.Source(id); !ok || s.Path() != archive {
		t.Fatalf("archived lookup did not retain its path: %+v", s)
	}
	if _, ok := n.agent(id); !ok {
		t.Fatal("archived rollout not bound to its observed pane")
	}
}

func TestColdHerdrUUIDWaitsForItsRolloutHome(t *testing.T) {
	n := remoteTestNode(t)
	root := t.TempDir()
	other := canonicalCodexHome(filepath.Join(root, ".codex"), n.home)
	n.codexPool.Configure(proto.CodexConfig{Homes: []string{other}})
	a := host.Agent{Agent: "codex", PaneID: "w1:p1", Cwd: n.home, AgentStatus: proto.StatusIdle,
		AgentSession: &host.AgentSession{Kind: "id", Value: remoteRaw}}
	n.setAgentsAt([]host.Agent{a}, 0, nil)
	if _, ok := n.agent(remoteRaw); ok {
		t.Fatal("pane with no home evidence became a controllable default-home UUID")
	}
	if _, ok := n.codexPool.Source(remoteRaw); ok {
		t.Fatal("unknown pane manufactured a default-home source")
	}
	writeThread(t, root, remoteRaw, n.home, "from the other home")
	path := codexhistory.RolloutPath(other, remoteRaw)
	n.codexPool.Configure(proto.CodexConfig{Homes: []string{other}})
	id := n.codexPool.Register(other, remoteRaw, path)
	if id == remoteRaw {
		t.Fatal("test home must be distinct from the legacy home")
	}
	n.setAgentsAt([]host.Agent{a}, 0, nil)
	if got, ok := n.agent(id); !ok || got.PaneID != a.PaneID {
		t.Fatal("resolved alternative home pane missing")
	}
}

func TestHerdrRefreshIsolatesBlockedRolloutFromOtherAgents(t *testing.T) {
	n := boundedTestNode(t)
	const healthyID = "eeee0000-0000-4000-8000-000000000002"
	slowRoot, fastRoot := t.TempDir(), t.TempDir()
	writeThread(t, slowRoot, remoteRaw, n.home, "slow")
	writeThread(t, fastRoot, healthyID, n.home, "fast")
	slow, fast := canonicalCodexHome(filepath.Join(slowRoot, ".codex"), n.home), canonicalCodexHome(filepath.Join(fastRoot, ".codex"), n.home)
	slowPath, fastPath := codexhistory.RolloutPath(slow, remoteRaw), codexhistory.RolloutPath(fast, healthyID)
	n.codexPool.Configure(proto.CodexConfig{Homes: []string{slow, fast}})
	raw := func(pane, id string) host.Agent {
		return host.Agent{Agent: "codex", PaneID: pane, Cwd: n.home, AgentStatus: proto.StatusIdle, AgentSession: &host.AgentSession{Kind: "id", Value: id}}
	}
	a, b := raw("w1:p1", remoteRaw), raw("w1:p2", healthyID)
	n.codexPool.BindPane(a.PaneID, slow)
	n.codexPool.BindPane(b.PaneID, fast)
	n.runtimes = newRuntimeDir()
	rh := linkRuntime(t, n.runtimes, nil, 0, runtimewire.Hello{Runtime: "runtime"})
	n.runtimes.SetSessions(rh, []proto.Session{{SessionID: "runtime-healthy", Agent: "runtime", SourceKind: "runtime", Status: proto.StatusIdle}})
	slowID, fastID := n.codexPool.Register(slow, remoteRaw, slowPath), n.codexPool.Register(fast, healthyID, fastPath)
	n.setAgentsAt([]host.Agent{a, b}, 0, nil)
	if _, ok := n.agent(slowID); !ok {
		t.Fatal("expected the first host pass to see the slow pane while healthy")
	}
	lock := codexhistory.CacheFor(slow)
	lock.Acquire("test-block-pane-rollout")
	var once sync.Once
	release := func() { once.Do(lock.Release) }
	defer func() {
		release()
		n.IndexCodexHome(slow, time.Now().Add(5*time.Second))
	}()
	n.IndexCodexHome(slow, time.Time{})
	done := make(chan []proto.Session, 1)
	go func() { done <- n.listing().List(context.Background(), false) }()
	select {
	case rows := <-done:
		if !slices.ContainsFunc(rows, func(s proto.Session) bool {
			return s.SessionID == slowID && s.Status == proto.StatusUnknown && s.Capabilities != nil && !s.Capabilities.Send && !s.Capabilities.Terminal
		}) {
			t.Fatal("list between host refreshes still advertised the blocked live pane")
		}
	case <-time.After(2 * time.Second):
		release()
		<-done
		t.Fatal("list between host refreshes waited for the blocked rollout")
	}
	go func() {
		n.setAgentsAt([]host.Agent{a, b}, 0, nil)
		done <- n.listing().List(context.Background(), false)
	}()
	select {
	case ss := <-done:
		for _, id := range []string{fastID, "runtime-healthy"} {
			if !slices.ContainsFunc(ss, func(s proto.Session) bool { return s.SessionID == id }) {
				t.Fatalf("other row %s missing", id)
			}
		}
		for _, s := range ss {
			if s.SessionID == slowID && s.Capabilities != nil && (s.Capabilities.Send || s.Capabilities.Terminal) {
				t.Fatalf("unverified pane advertised control: %s", s.SessionID)
			}
		}
	case <-time.After(2 * time.Second):
		release()
		<-done
		t.Fatal("one inaccessible Codex home held the host refresh and the unrelated runtime")
	}
	release()
	waitFor(t, "slow pane recovered", func() bool { n.setAgentsAt([]host.Agent{a, b}, 0, nil); _, ok := n.agent(slowID); return ok })
}

func TestVerifiedHerdrPaneDoesNotNeedAHistoryScanSlot(t *testing.T) {
	n := remoteTestNode(t)
	root := t.TempDir()
	writeThread(t, root, remoteRaw, n.home, "active pane")
	home := canonicalCodexHome(filepath.Join(root, ".codex"), n.home)
	n.codexPool.Configure(proto.CodexConfig{Homes: []string{home}})
	a := host.Agent{Agent: "codex", PaneID: "w1:p1", Cwd: n.home, AgentStatus: proto.StatusIdle,
		AgentSession: &host.AgentSession{Kind: "id", Value: remoteRaw}}
	n.codexPool.BindPane(a.PaneID, home)
	// The catalog's filesystem slots can all be waiting on unrelated homes. Live
	// pane lookup has its own small bound and just verified the active rollout.
	defer fillHomeScanSlotsForTest()()
	n.setAgentsAt([]host.Agent{a}, 0, nil)
	id := codexhome.SourceID(home, remoteRaw, n.codexPool.Inventory().LegacyHome)
	for _, row := range n.listing().List(context.Background(), false) {
		if row.SessionID == id && row.PaneID == a.PaneID && row.Status != proto.StatusUnknown {
			return
		}
	}
	t.Fatal("the healthy pane lost its live row when unrelated history scans exhausted the slots")
}

func TestHerdrFollowsCodexInPlaceRewriteAndLegacyHookBinary(t *testing.T) {
	if !codexhooks.Binary("/opt/bin/"+compat.DaemonBinary) || !codexhooks.Binary("/opt/bin/"+compat.NodeUpgrade+".exe") {
		t.Fatal("codexhooks.Binary rejected legacy daemon or node binary")
	}
	n, childID := remoteTestNode(t), "f8000000-0000-4000-8000-000000000002"
	writeThread(t, n.home, remoteRaw, n.home, "original")
	home := n.codexHome()
	childPath := filepath.Join(filepath.Dir(codexhistory.RolloutPath(home, remoteRaw)), "rollout-2026-12-15T17-16-37-"+childID+".jsonl")
	meta := `{"timestamp":"2026-12-15T17:16:37Z","type":"session_meta","payload":{"id":"` + childID + `","forked_from_id":"` + remoteRaw + `","cwd":` + strconv.Quote(n.home) + `,"source":"cli","thread_source":"user"}}` + "\n"
	idx := `{"id":"` + remoteRaw + `","thread_name":"Shared Title"}` + "\n" + `{"id":"` + childID + `","thread_name":"Shared Title"}` + "\n"
	if os.WriteFile(childPath, []byte(meta), 0o600) != nil || os.WriteFile(filepath.Join(home, "session_index.jsonl"), []byte(idx), 0o600) != nil {
		t.Fatal("write fixture failed")
	}
	codexhistory.Expire(home, true)
	if f, err := os.Open(childPath); err != nil {
		t.Fatal(err)
	} else {
		defer f.Close()
	}
	a := host.Agent{Agent: "codex", PaneID: "w1:p1", Cwd: n.home, AgentStatus: proto.StatusDone, Title: "Shared Title | repo", AgentSession: &host.AgentSession{Kind: "id", Value: remoteRaw}}
	fixturePaneProcess(n, home, a.PaneID, os.Getpid(), procStartMarkOf(os.Getpid()))
	n.setAgentsAt([]host.Agent{a}, 0, nil)
	if _, ok := n.agent(childID); !ok {
		t.Fatalf("pane did not follow rewrite to %s; agents=%v", childID, n.panes.View().AgentsSnapshot())
	}
}

// A switch from Claude Code starts Codex in the pane that session ran in, and the pane stays bound to it until the new
// thread shows (#34362). The lists in between must not take that Claude id for the pane's Codex thread: registered as
// one, it was at once an id of both products, blocked for good, so the earlier session could never be read again.
func TestCodexPaneStillBoundToAClaudeSessionIsNotItsThread(t *testing.T) {
	for _, pane := range []string{"w1:p1", "orca:tab1"} {
		n := remoteTestNode(t)
		const claudeID = "aaaa0000-0000-4000-8000-0000000c1a0d"
		n.mu.Lock()
		n.panes = boundPanes(map[string]string{pane: claudeID})
		n.localTranscripts.Paths().Replace(map[string]string{claudeID: filepath.Join(n.home, ".claude", "projects", "-code", claudeID+".jsonl")}, nil)
		n.mu.Unlock()
		n.setAgentsAt([]host.Agent{{Agent: "codex", PaneID: pane, Cwd: n.home, AgentStatus: proto.StatusIdle}}, 0, nil)
		if _, listed := n.agent(claudeID); listed || n.CodexBlocked(claudeID) {
			t.Fatalf("pane %s: the Claude session it is still bound to became its Codex thread (listed %v) and a blocked id", pane, listed)
		}
		if _, known := n.codexPool.Source(claudeID); known {
			t.Fatalf("pane %s: a Codex thread was made up from the Claude session id", pane)
		}
	}
}
