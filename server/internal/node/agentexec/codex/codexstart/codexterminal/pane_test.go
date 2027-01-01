package codexterminal

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/proto"
)

// A timed-out pane lookup is superseded after codexPaneReadRetry so a recovered filesystem or updated owner can
// restore the live pane without waiting forever on an earlier wedged syscall, while per-pane inflight capping keeps
// one permanently wedged mount from starving healthy panes.
func TestCodexPaneIdentitySupersedesTimedOutReadAfterCooldown(t *testing.T) {
	const retry = 40 * time.Millisecond

	t.Run("supersedes wedged lookup after cooldown once home switches", func(t *testing.T) {
		n, userHome := fixture(t)
		n.Reads.retry = retry
		slowRoot, fastRoot := t.TempDir(), t.TempDir()
		const fastID = "f6000000-0000-4000-8000-000000000002"
		writeThread(t, slowRoot, remoteRaw, userHome, "slow")
		writeThread(t, fastRoot, fastID, userHome, "fast")
		slow := codexhome.CanonicalHome(filepath.Join(slowRoot, ".codex"), userHome, func(p string) string { return p })
		fast := codexhome.CanonicalHome(filepath.Join(fastRoot, ".codex"), userHome, func(p string) string { return p })
		n.Pool.Configure(proto.CodexConfig{Homes: []string{slow, fast}})
		a := host.Agent{Agent: "codex", PaneID: "w1:p1", Cwd: userHome, AgentStatus: proto.StatusIdle,
			AgentSession: &host.AgentSession{Kind: "id", Value: remoteRaw}}
		n.Pool.BindPane(a.PaneID, slow)

		slowLock := codexhistory.CacheFor(slow)
		slowLock.Acquire("test-block-pane-retry")
		var once sync.Once
		release := func() { once.Do(slowLock.Release) }
		defer release()

		// 1. First lookup blocks on slow home and times out.
		if _, ok := n.PaneIdentity(a, "", false, nil, time.Now().Add(20*time.Millisecond), ""); ok {
			t.Fatal("blocked lookup reported ok")
		}
		// 2. Immediate retry before cooldown does not spawn a second worker.
		if _, ok := n.PaneIdentity(a, "", false, nil, time.Now().Add(5*time.Millisecond), ""); ok {
			t.Fatal("retry before cooldown reported ok")
		}
		n.Reads.Lock()
		beforeCooldown := n.Reads.inflight[a.PaneID]
		n.Reads.Unlock()
		if beforeCooldown != 1 {
			t.Fatalf("inflight before cooldown = %d, want 1", beforeCooldown)
		}

		// 3. After cooldown, the pane's owner points to the healthy home while the old syscall is still wedged.
		waitFor(t, "pane lookup retry cooldown", func() bool {
			n.Reads.Lock()
			defer n.Reads.Unlock()
			for _, read := range n.Reads.pending {
				return time.Since(read.started) >= retry
			}
			return false
		})
		a.AgentSession = &host.AgentSession{Kind: "id", Value: fastID}

		n.Pool.BindPane(a.PaneID, fast)

		want := codexhome.SourceID(fast, fastID, n.Pool.Inventory().LegacyHome)
		match, ok := n.PaneIdentity(a, "", false, nil, time.Now().Add(time.Second), "")
		if !ok || match.ID != want {
			t.Fatalf("after cooldown supersede: match=%+v ok=%v, want id=%s", match, ok, want)
		}

		// Release the wedged worker and verify inflight count drains cleanly.
		release()
		waitFor(t, "wedged pane worker drains", func() bool {
			n.Reads.Lock()
			defer n.Reads.Unlock()
			return n.Reads.inflight[a.PaneID] == 0
		})
	})

	t.Run("per-pane cap prevents a permanently wedged mount from starving healthy panes", func(t *testing.T) {
		n, userHome := fixture(t)
		n.Reads.retry = retry
		slowRoot, fastRoot := t.TempDir(), t.TempDir()
		const fastID = "f7000000-0000-4000-8000-000000000002"
		writeThread(t, slowRoot, remoteRaw, userHome, "slow")
		writeThread(t, fastRoot, fastID, userHome, "fast")
		slow := codexhome.CanonicalHome(filepath.Join(slowRoot, ".codex"), userHome, func(p string) string { return p })
		fast := codexhome.CanonicalHome(filepath.Join(fastRoot, ".codex"), userHome, func(p string) string { return p })
		n.Pool.Configure(proto.CodexConfig{Homes: []string{slow, fast}})
		a := host.Agent{Agent: "codex", PaneID: "w1:p1", Cwd: userHome, AgentStatus: proto.StatusIdle,
			AgentSession: &host.AgentSession{Kind: "id", Value: remoteRaw}}
		b := host.Agent{Agent: "codex", PaneID: "w1:p2", Cwd: userHome, AgentStatus: proto.StatusIdle,
			AgentSession: &host.AgentSession{Kind: "id", Value: fastID}}
		n.Pool.BindPane(a.PaneID, slow)
		n.Pool.BindPane(b.PaneID, fast)

		slowLock := codexhistory.CacheFor(slow)
		slowLock.Acquire("test-block-pane-cap")
		var once sync.Once
		release := func() { once.Do(slowLock.Release) }
		defer release()

		for range 5 {
			n.PaneIdentity(a, "", false, nil, time.Now().Add(5*time.Millisecond), "")
			waitFor(t, "next pane retry", func() bool {
				n.Reads.Lock()
				defer n.Reads.Unlock()
				for _, read := range n.Reads.pending {
					return time.Since(read.started) >= retry
				}
				return false
			})
		}
		n.Reads.Lock()
		inflight := n.Reads.inflight[a.PaneID]
		n.Reads.Unlock()
		if inflight > codexPaneMaxInflight {
			t.Fatalf("wedged pane consumed %d workers, want at most %d", inflight, codexPaneMaxInflight)
		}
		want := codexhome.SourceID(fast, fastID, n.Pool.Inventory().LegacyHome)
		if match, ok := n.PaneIdentity(b, "", false, nil, time.Now().Add(time.Second), ""); !ok || match.ID != want {
			t.Fatalf("healthy pane starved by wedged pane: match=%+v ok=%v", match, ok)
		}
		release()
		waitFor(t, "wedged workers drain", func() bool {
			n.Reads.Lock()
			defer n.Reads.Unlock()
			return n.Reads.inflight[a.PaneID] == 0
		})
	})
}

// A lookup that finishes after the pane went on to another session is not the new session's answer.
func TestCodexPaneIdentityDropsAnEarlierOccupantsRead(t *testing.T) {
	n, userHome := fixture(t)
	done := make(chan struct{})
	const nextID = "f9000000-0000-4000-8000-000000000002"
	a := host.Agent{Agent: "codex", PaneID: "w1:p1", Cwd: userHome, AgentSession: &host.AgentSession{Kind: "id", Value: nextID}}
	n.Pool.BindPane(a.PaneID, n.Home)
	close(done)
	n.Reads.pending = map[string]*codexPaneRead{a.PaneID: {done: done, result: PaneMatch{ID: remoteRaw},
		query: codexPaneQuery{home: n.Home, reported: remoteRaw}}}
	want := codexhome.SourceID(n.Home, nextID, n.Pool.Inventory().LegacyHome)
	if match, ok := n.PaneIdentity(a, "", false, nil, time.Now().Add(5*time.Second), ""); !ok || match.ID != want {
		t.Fatalf("pane identity = %+v, %v, want %s", match, ok, want)
	}
	if s, ok := n.Pool.Source(want); !ok || s.Home() != n.Home || s.Thread() != nextID { // its rollout is not written yet
		t.Fatalf("source of the listed pane = %+v, %v", s, ok)
	}
}

const remoteRaw = "11111111-2222-3333-4444-555555555555"

func fixture(t *testing.T) (Identity, string) {
	home := t.TempDir()
	r := codexdaemon.NewRegistry()
	r.Local(home, filepath.Join(home, ".persona"), "", "", "", log.Default())
	r.AllowTemporaryHomes(true)
	r.Configure(proto.CodexConfig{})
	return Identity{Home: filepath.Join(home, ".codex"), Pool: r, Reads: new(PaneReads), Processes: new(Processes), Hooks: new(codexhooks.Book)}, home
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for !ok() {
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", what)
		case <-tick.C:
		}
	}
}

// writeThread writes Codex thread id's rollout in ~/.codex: its session_meta in cwd, and first as its first message
// when not empty.
func writeThread(t *testing.T, home, id, cwd, first string) {
	t.Helper()
	day := time.Now()
	dir := filepath.Join(home, ".codex", "sessions", day.Format("2006"), day.Format("01"), day.Format("02"))
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	meta, _ := json.Marshal(map[string]any{"timestamp": now, "type": "session_meta", "payload": map[string]any{"id": id, "cwd": cwd,
		"originator": "codex-tui", "source": "cli"}})
	lines := string(meta) + "\n"
	if first != "" {
		user, _ := json.Marshal(map[string]any{"timestamp": now, "type": "event_msg", "payload": map[string]any{"type": "item_completed",
			"item": map[string]any{"type": "UserMessage", "id": "u1", "content": []any{map[string]any{"type": "text", "text": first}}}}})
		lines += string(user) + "\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "rollout-2026-11-12T10-00-00-"+id+".jsonl"), []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}

}

const (
	threadMain = "01a00000-0000-7000-8000-00000000000a"
	threadOld  = "01a00000-0000-7000-8000-00000000000c"
	threadNew  = "01a00000-0000-7000-8000-00000000000d"
)

// Codex writes its thread_spawn subagents' rollouts next to the conversation, in the same directory and newer.
func TestCodexSessionSkipsSubagents(t *testing.T) {
	now := time.Now()
	n := Identity{Home: t.TempDir(), Tracker: new(codexhome.PaneTracker)}
	writeMetaRollout(t, n.Home, threadMain, `{"id":"`+threadMain+`","session_id":"`+threadMain+`","cwd":"/work/app","source":"cli","thread_source":"user"}`, now.Add(-time.Hour))
	writeMetaRollout(t, n.Home, threadNew, `{"id":"`+threadNew+`","session_id":"`+threadMain+`","parent_thread_id":"`+threadMain+`","cwd":"/work/app","source":{"subagent":{"thread_spawn":{"parent_thread_id":"`+threadMain+`","depth":1}}},"thread_source":"subagent"}`, now)
	// An old file predates the first full listing. The recent scan must exclude it,
	// but a lookup by id must read its header on demand.
	old := time.Date(2020, 1, 2, 3, 4, 5, 0, time.Local)
	writeMetaRollout(t, n.Home, threadOld, `{"id":"`+threadOld+`","session_id":"`+threadMain+`","cwd":"/work/app","source":{"subagent":{"other":"guardian"}}}`, old)
	if got := n.Guess(codexhome.PaneUpdate{}, host.Agent{Cwd: "/work/app"}, map[string]host.Agent{}); got != threadMain {
		t.Fatalf("codexSession = %s, want the conversation", got)
	}
	if got := codexhistory.MainThread(n.Home, threadNew); got != threadMain {
		t.Fatalf("a subagent maps to %s", got)
	}
	if got := codexhistory.MainThread(n.Home, threadMain); got != threadMain {
		t.Fatalf("the conversation maps to %s", got)
	}

	for _, r := range codexhistory.Rollouts(n.Home) {
		if r.ID == threadOld {
			t.Fatal("the old rollout was included in the recent scan")
		}
	}
	if got := codexhistory.MainThread(n.Home, threadOld); got != threadMain {
		t.Fatalf("an old subagent maps to %s", got)
	}
}

func writeMetaRollout(t *testing.T, home, id, payload string, mtime time.Time) {
	t.Helper()
	day := filepath.Join(home, "sessions", mtime.Format("2006"), mtime.Format("01"), mtime.Format("02"))
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(day, "rollout-"+mtime.Format("2006-01-02T15-04-05")+"-"+id+".jsonl")
	line := `{"timestamp":"` + mtime.UTC().Format(time.RFC3339) + `","type":"session_meta","payload":` + payload + "}\n"
	if err := os.WriteFile(p, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}
