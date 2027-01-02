//go:build !node_shard || node_codex

package node

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart/codexterminal"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
)

func TestCodexIndexListsHealthyHomeWhileAnotherScanIsBlocked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := boundedTestNode(t)
		slowRoot := t.TempDir()
		slowHome := canonicalCodexHome(filepath.Join(slowRoot, ".codex"), n.home)
		const slowID = "aaaa0000-0000-4000-8000-000000000001"
		const healthyID = "bbbb0000-0000-4000-8000-000000000002"
		writeThread(t, slowRoot, slowID, n.home, "first")
		writeThread(t, n.home, healthyID, n.home, "second")
		n.codexPool.Configure(proto.CodexConfig{Homes: []string{slowHome}})
		entered, unblock := blockCodexGlobsFor(t, n, slowHome, &codexAppDBGlob)
		// Have a scan in flight before the list arrives.
		n.IndexCodexHome(slowHome, time.Time{})
		<-entered
		has := func(rows []proto.Session, id string) bool {
			return slices.ContainsFunc(rows, func(s proto.Session) bool { return s.SourceThreadID == id })
		}
		rows := n.codexSessions(map[string]bool{})
		if !has(rows, healthyID) || has(rows, slowID) {
			t.Fatalf("listing while a home is blocked: %d rows, healthy=%v, blocked=%v", len(rows), has(rows, healthyID), has(rows, slowID))
		}
		unblock()
		rows = n.codexSessions(map[string]bool{})
		if !has(rows, slowID) || !has(rows, healthyID) {
			t.Fatal("the released home did not return to the list")
		}
	})
}

func TestCodexHomeUnavailableLogRateLimit(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	synctest.Test(t, func(t *testing.T) {
		n := boundedTestNode(t)
		home := canonicalCodexHome(n.codexHome(), n.home)
		other := canonicalCodexHome(t.TempDir(), n.home)
		writeCodexTestRollout(t, home, "aaaa0000-0000-4000-8000-000000000001", n.home, "codex-tui", "cli", time.Now().Add(-24*time.Hour))
		if list := codexhistory.Rollouts(home); len(list) != 1 {
			t.Fatalf("priming the completed rollout snapshot produced %d rows", len(list))
		}
		var logs bytes.Buffer
		n.logger = log.New(&logs, "", 0)
		index := n.codexPool.Index()
		enteredHome, releaseHome := blockHomeProbe(index, home)
		defer releaseHome()
		<-enteredHome
		list := func() { n.codexSessions(map[string]bool{}) }
		wantLog := func(want string) {
			t.Helper()
			if got := logs.String(); got != want {
				t.Fatalf("log = %q, want %q", got, want)
			}
			logs.Reset()
		}
		list()
		wantLog(fmt.Sprintf("codex home unavailable home=%q reason=probe_running snapshot_rows=1 scan_ms=0 probe_ms=0 refresh_ms=0 suppressed=0 holder=- held_ms=0\n", home))
		synctest.Sleep(59 * time.Second)
		enteredOther, releaseOther := blockHomeProbe(index, other)
		defer releaseOther()
		<-enteredOther
		n.codexPool.Configure(proto.CodexConfig{Homes: []string{other}})
		list()
		wantLog(fmt.Sprintf("codex home unavailable home=%q reason=probe_running snapshot_rows=0 scan_ms=0 probe_ms=0 refresh_ms=0 suppressed=0 holder=- held_ms=0\n", other))

		synctest.Sleep(2 * time.Second)
		list()
		wantLog(fmt.Sprintf("codex home unavailable home=%q reason=scan_or_probe_stalled snapshot_rows=1 scan_ms=0 probe_ms=61000 refresh_ms=0 suppressed=1 holder=- held_ms=0\n", home))
	})
}

func TestCodexSessionsCarryGoalAndPlan(t *testing.T) {
	n := remoteTestNode(t)
	const threadID = "cccc0000-0000-4000-8000-000000000003"
	writeThread(t, n.home, threadID, n.home, "fix the parser")
	matches, err := filepath.Glob(filepath.Join(n.home, ".codex", "sessions", "*", "*", "*", "rollout-*-"+threadID+".jsonl"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("find rollout: matches=%v err=%v", matches, err)
	}
	rollout := matches[0]
	extra := `{"timestamp":"2026-11-22T10:00:02Z","type":"event_msg","payload":{"type":"thread_goal_updated","goal":{"objective":"Keep all tests green","status":"active","tokensUsed":120,"tokenBudget":1000,"timeUsedSeconds":15}}}` + "\n" +
		`{"timestamp":"2026-11-22T10:00:03Z","type":"response_item","payload":{"type":"function_call","name":"update_plan","call_id":"call_reg_1","arguments":"{\"plan\":[{\"step\":\"Reproduce\",\"status\":\"completed\"},{\"step\":\"Fix\",\"status\":\"in_progress\"}]}"}}` + "\n" +
		`{"timestamp":"2026-11-22T10:00:04Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_reg_1","output":"Plan updated"}}` + "\n"
	f, err := os.OpenFile(rollout, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(extra); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	rows := n.codexSessions(map[string]bool{})
	var found *proto.Session
	for i := range rows {
		if rows[i].SourceThreadID == threadID {
			found = &rows[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("codexSessions did not return thread %s: %+v", threadID, rows)
	}
	if found.Goal == nil || found.Goal.Objective != "Keep all tests green" || found.Goal.Status != proto.GoalActive {
		t.Fatalf("codexSessions Goal = %+v, want active goal", found.Goal)
	}
	if found.Plan == nil || found.Plan.Done != 1 || found.Plan.Total != 2 || found.Plan.Current != "Fix" {
		t.Fatalf("codexSessions Plan = %+v, want 1/2 Fix", found.Plan)
	}
}

// Other homes hold every scan slot. A home nothing runs in keeps its rows and the list stays complete; one the list cannot
// vouch for makes it incomplete, so the hub keeps the state marks of what is not listed, and offers no stale controls.
func TestCodexIndexRetainsObservedRowsWhenWorkersAreBusy(t *testing.T) {
	const id = "cccc0000-0000-4000-8000-000000000003"
	for name, change := range map[string]func(n *Node, home string){
		"idle": nil,
		"not scanned": func(n *Node, _ string) {
			setCheckedProcesses(n, func() ([]codexdiscovery.Process, bool) { return nil, false })
			n.codexPool.Discover()
		},
		"running": func(n *Node, home string) {
			fixtureDiscovery{Node: n, process: codexdiscovery.Process{Home: home}}.discover()
		},
		"new thread":   func(n *Node, home string) { n.codexPool.Register(home, "cccc0000-0000-4000-8000-000000000014", "") },
		"never listed": func(n *Node, home string) { n.codexPool.Configure(proto.CodexConfig{Homes: []string{home + "-other"}}) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n := boundedTestNode(t)
				writeThread(t, n.home, id, n.home, "keep this history")
				n.codexPool.Discover()
				list := func(seen map[string]bool) ([]proto.Session, bool) {
					pass := newListRound()
					return (codexCLI{plainCLI{n}}).CodexSessionsIn(seen, pass), n.listing().Incomplete(pass, false)
				}
				before, incomplete := list(map[string]bool{})
				if len(before) != 1 || before[0].SessionID != id || incomplete {
					t.Fatalf("initial list = %v, incomplete %t", before, incomplete)
				}
				synctest.Wait() // the index worker has returned its slot
				n.codexPool.Index().Invalidate(canonicalCodexHome(n.codexHome(), n.home))
				defer fillHomeScanSlotsForTest()()
				if change != nil {
					change(n, canonicalCodexHome(n.codexHome(), n.home))
				}
				for range 2 { // the second list starts from what the first carried over
					seen := map[string]bool{}
					rows, incomplete := list(seen)
					if len(rows) != 1 || !seen[id] || rows[0].Title != before[0].Title || incomplete != (change != nil) {
						t.Fatalf("rows = %+v, incomplete %t; before %+v", rows, incomplete, before)
					}
					carried := change == nil || name == "never listed" // the other home is the one missing
					if carried && !reflect.DeepEqual(rows, before) || !carried && (rows[0].Status != proto.StatusUnknown || rows[0].Capabilities.Send) {
						t.Fatalf("a busy index changed an idle row or vouched for another: %+v", rows)
					}
				}
				if dupe, _ := list(map[string]bool{id: true}); len(dupe) != 0 {
					t.Fatalf("a live row was duplicated with stale history: %v", dupe)
				}
			})
		})
	}
}

func TestCodexFirstMessageFindsHealthyHomePastABlockedOne(t *testing.T) {
	for _, waiting := range []bool{false, true} {
		name := "start"
		if waiting {
			name = "empty pane receives its first message"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n := boundedTestNode(t)
				slowRoot, fastRoot := t.TempDir(), t.TempDir()
				const oldID = "dddd0000-0000-4000-8000-000000000004"
				const newID = "eeee0000-0000-4000-8000-000000000005"
				const prompt = "use the selected profile"
				began := time.Now()
				writeThread(t, slowRoot, oldID, n.home, "another request")
				writeThread(t, fastRoot, newID, n.home, prompt)
				slowHome := canonicalCodexHome(filepath.Join(slowRoot, ".codex"), n.home)
				fastHome := canonicalCodexHome(filepath.Join(fastRoot, ".codex"), n.home)
				n.codexPool.Configure(proto.CodexConfig{Homes: []string{slowHome, fastHome}})
				cache := codexhistory.CacheFor(slowHome)
				cache.Acquire("test-block-first-message")
				ctx, cancel := context.WithCancel(t.Context())
				result := make(chan string, 1)
				done := make(chan struct{})
				go func() {
					defer close(done)
					if waiting {
						w := panes.NewWait("", "pane", n.home, began, false, "")
						for _, thread := range n.waitDriver().Candidates(w, codexterminal.Held{}) {
							if thread.First == prompt {
								result <- thread.ID
								return
							}
						}
						result <- ""
						return
					}
					id, _ := n.codexStarter().WaitThread(ctx, "pane", n.home, prompt, began)
					result <- id
				}()
				defer func() { cancel(); cache.Release(); <-done }()
				want := codexhome.SourceID(fastHome, newID, n.codexPool.Inventory().LegacyHome)
				select {
				case id := <-result:
					if id != want {
						t.Fatalf("first message matched %q, want %q", id, want)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("an unrelated home held up the first message")
				}
			})
		})
	}
}

// A stalled rollout cache must not block other homes while the index still reports the home fresh.
func TestCodexListDoesNotBlockWhenMutexTakenAfterFreshIndex(t *testing.T) {
	n := boundedTestNode(t)
	slowRoot := t.TempDir()
	slowHome := canonicalCodexHome(filepath.Join(slowRoot, ".codex"), n.home)
	const slowID = "f0000000-0000-4000-8000-000000000001"
	const healthyID = "f0000000-0000-4000-8000-000000000002"
	writeThread(t, slowRoot, slowID, n.home, "slow thread")
	writeThread(t, n.home, healthyID, n.home, "healthy thread")
	n.codexPool.Configure(proto.CodexConfig{Homes: []string{slowHome}})

	// Warm both homes so index freshness is set and lastRows holds an observed row for slowHome.
	initial := n.codexSessions(map[string]bool{})
	if len(initial) != 2 {
		t.Fatalf("initial list = %d rows, want 2", len(initial))
	}
	slowPublicID := codexhome.SourceID(slowHome, slowID, n.codexPool.Inventory().LegacyHome)

	// Keep the index fresh while the lock exceeds its own grace period.
	const grace = time.Nanosecond
	fixtureIndex(n, codexhome.NewHomeIndex(0, 0, grace))
	primeCodexHome(n.codexPool.Index(), slowHome, true, false, time.Minute)

	// Also place a live non-Herdr Codex pane on slowHome so sessionList exercises codexTitleIn/transcriptPathIn directly.
	n.mu.Lock()
	seedLiveAgents(n, map[string]host.Agent{
		slowPublicID: {Agent: "codex", PaneID: "tmux:%1", Cwd: n.home, AgentStatus: proto.StatusIdle, Title: "slow pane"},
	})
	n.mu.Unlock()
	cache := codexhistory.CacheFor(slowHome)
	cache.Acquire("test-holder")
	var once sync.Once
	release := func() { once.Do(cache.Release) }
	defer release()
	waitFor(t, "rollout cache lock past grace", func() bool {
		_, held := cache.Holder()
		return held >= grace
	})

	// 1. CodexSessionsIn must not block on threadTitle/listedCodexSource despite fresh index.
	historyDone := make(chan []proto.Session, 1)
	go func() { historyDone <- n.codexSessions(map[string]bool{}) }()
	select {
	case rows := <-historyDone:
		var sawHealthy, sawSlowUnavailable bool
		for _, r := range rows {
			if r.SourceThreadID == healthyID && r.Status != proto.StatusUnknown {
				sawHealthy = true
			}
			if r.SessionID == slowPublicID && r.Status == proto.StatusUnknown &&
				r.Capabilities != nil && !r.Capabilities.Send && !r.Capabilities.Terminal {
				sawSlowUnavailable = true
			}
		}
		if !sawHealthy || !sawSlowUnavailable {
			t.Fatalf("codexSessions with locked mutex after fresh index: healthy=%v slowUnavailable=%v rows=%+v", sawHealthy, sawSlowUnavailable, rows)
		}
	case <-time.After(2 * time.Second):
		release()
		<-historyDone
		t.Fatal("codexSessions blocked on rollout cache mutex after index reported fresh")
	}

	// 2. sessionListIn must not block on codexTitleIn/transcriptPathIn for the live Codex pane either.
	listDone := make(chan []proto.Session, 1)
	go func() { listDone <- n.listing().List(context.Background(), false) }()
	select {
	case rows := <-listDone:
		var sawHealthy, sawSlowUnavailable bool
		for _, r := range rows {
			if r.SourceThreadID == healthyID && r.Status != proto.StatusUnknown {
				sawHealthy = true
			}
			if r.SessionID == slowPublicID && r.Status == proto.StatusUnknown &&
				r.Capabilities != nil && !r.Capabilities.Send && !r.Capabilities.Terminal {
				sawSlowUnavailable = true
			}
		}
		if !sawHealthy || !sawSlowUnavailable {
			t.Fatalf("sessionList with locked mutex on live pane: healthy=%v slowUnavailable=%v rows=%+v", sawHealthy, sawSlowUnavailable, rows)
		}
	case <-time.After(2 * time.Second):
		release()
		<-listDone
		t.Fatal("sessionList blocked on live pane rollout cache mutex")
	}
}

func TestCodexListKeepsLiveHerdrControlsDuringRolloutCacheContention(t *testing.T) {
	n := boundedTestNode(t)
	const id = "f0000000-0000-4000-8000-000000000003"
	writeThread(t, n.home, id, n.home, "live pane")
	if rows := n.codexSessions(map[string]bool{}); len(rows) != 1 {
		t.Fatalf("initial history list = %d rows, want 1", len(rows))
	}
	n.mu.Lock()
	seedLiveAgents(n, map[string]host.Agent{
		id: {Agent: "codex", PaneID: "w1:p1", Cwd: n.home, AgentStatus: proto.StatusIdle, Title: "live pane"},
	})
	n.mu.Unlock()
	initial := n.listing().List(context.Background(), false)
	if !slices.ContainsFunc(initial, func(s proto.Session) bool {
		return s.SessionID == id && s.PaneID == "w1:p1" && s.Capabilities != nil && s.Capabilities.Send
	}) {
		t.Fatalf("initial live pane was not healthy: %+v", initial)
	}
	cache := codexhistory.CacheFor(n.codexHomeOf(id))
	cache.Acquire("test-hold-live-history")
	defer cache.Release()
	rows := n.listing().List(context.Background(), false)
	var row proto.Session
	found := false
	for _, candidate := range rows {
		if candidate.SessionID == id {
			row, found = candidate, true
			break
		}
	}
	if !found || row.Status != proto.StatusIdle || row.PaneID != "w1:p1" || row.Capabilities == nil ||
		!row.Capabilities.Read || !row.Capabilities.Send || !row.Capabilities.Terminal {
		t.Fatalf("live Herdr pane lost its controls during rollout-cache contention: %+v", row)
	}
}

// A not-yet-created home gets a short retry so post-startup creation appears promptly; non-dir/broken stats are not cached healthy.
func TestCodexIndexRecoversNewlyCreatedHomeAndPropagatesStatFailure(t *testing.T) {
	n := remoteTestNode(t)
	lateRoot := t.TempDir()
	lateHome := canonicalCodexHome(filepath.Join(lateRoot, ".codex"), n.home)
	n.codexPool.Configure(proto.CodexConfig{Homes: []string{lateHome}})
	before := time.Now()
	if !n.IndexCodexHome(lateHome, time.Now().Add(codexhome.DefaultListWait)) {
		t.Fatal("a not-yet-created home should not fail readiness")
	}
	_ = before
	// The absent result is cached as a completed check; it must not be treated
	// as a present, readable home.
	if n.CodexHomeReadable(lateHome, time.Now().Add(codexhome.DefaultListWait)) {
		t.Fatal("fresh absent result was readable")
	}

	// Create the home with a thread after startup; it should appear once the short retry window elapses.
	const lateID = "f1000000-0000-4000-8000-000000000001"
	writeThread(t, lateRoot, lateID, n.home, "created after startup")
	waitFor(t, "newly created home's thread listed promptly", func() bool {
		return slices.ContainsFunc(n.codexSessions(map[string]bool{}), func(s proto.Session) bool {
			return s.SourceThreadID == lateID
		})
	})

	// A path that exists but is not a directory must report unavailable rather than a healthy fresh scan.
	notDir := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(notDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n.IndexCodexHome(notDir, time.Now().Add(codexhome.DefaultListWait)) {
		t.Fatal("non-directory home was reported as a healthy fresh scan")
	}
	if n.IndexCodexHome(notDir, time.Now().Add(codexhome.DefaultListWait)) {
		t.Fatal("cached non-directory home was reported as healthy on repeat check")
	}
}

// A failed scan (permission/mount/I/O) is not cached fresh, so the next bounded scan restores rows on recovery.
func TestCodexIndexDoesNotCacheFailedScanAsFresh(t *testing.T) {
	t.Run("available does not cache failed scan TTL", func(t *testing.T) {
		var index codexhome.HomeIndex
		var calls atomic.Int32
		if index.Available("flaky", time.Now().Add(codexhome.DefaultListWait), func() (time.Duration, bool) {
			calls.Add(1)
			return time.Minute, false
		}) {
			t.Fatal("failed scan was reported available")
		}
		if !index.Available("flaky", time.Now().Add(codexhome.DefaultListWait), func() (time.Duration, bool) {
			calls.Add(1)
			return time.Second, true
		}) {
			t.Fatal("recovered scan was blocked by a cached failure")
		}
		if calls.Load() != 2 {
			t.Fatalf("scan ran %d times, want 2", calls.Load())
		}
	})

	t.Run("recovered home lists immediately without waiting a second", func(t *testing.T) {
		n := remoteTestNode(t)
		root := t.TempDir()
		home := canonicalCodexHome(filepath.Join(root, ".codex"), n.home)
		// Start with a non-directory so IndexCodexHome returns false.
		if err := os.WriteFile(home, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		n.codexPool.Configure(proto.CodexConfig{Homes: []string{home}})
		if n.IndexCodexHome(home, time.Now().Add(codexhome.DefaultListWait)) {
			t.Fatal("non-directory home succeeded")
		}
		// Immediately replace it with a healthy Codex home containing a thread.
		if err := os.Remove(home); err != nil {
			t.Fatal(err)
		}
		const id = "f2000000-0000-4000-8000-000000000001"
		writeThread(t, root, id, n.home, "recovered immediately")
		rows := n.codexSessions(map[string]bool{})
		if !slices.ContainsFunc(rows, func(s proto.Session) bool { return s.SourceThreadID == id && s.Status != proto.StatusUnknown }) {
			t.Fatalf("recovered home was hidden by cached failure: %+v", rows)
		}
	})
}

// When a live pane or runtime claim suppresses a history row, retain the last snapshot so a later stall plus
// claim removal emits StatusUnknown instead of letting the thread vanish.
func TestCodexListPreservesSnapshotAcrossLiveOwnershipAndRuntimeClaims(t *testing.T) {
	t.Run("history -> healthy live ownership -> home stall -> pane removal -> recovery", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			n := boundedTestNode(t)
			slowRoot := t.TempDir()
			slowHome := canonicalCodexHome(filepath.Join(slowRoot, ".codex"), n.home)
			const slowID = "f3000000-0000-4000-8000-000000000001"
			const healthyID = "f3000000-0000-4000-8000-000000000002"
			writeThread(t, slowRoot, slowID, n.home, "observed history title")
			writeThread(t, n.home, healthyID, n.home, "healthy thread")
			n.codexPool.Configure(proto.CodexConfig{Homes: []string{slowHome}})
			slowPublicID := codexhome.SourceID(slowHome, slowID, n.codexPool.Inventory().LegacyHome)

			// 1. Observe thread as healthy history.
			initial := n.listing().List(context.Background(), false)
			var origTitle string
			for _, r := range initial {
				if r.SessionID == slowPublicID {
					origTitle = r.Title
				}
			}
			if origTitle == "" {
				t.Fatalf("initial history missing %s: %+v", slowPublicID, initial)
			}

			// 2. Healthy live ownership suppresses the history row via seen[id].
			n.mu.Lock()
			seedLiveAgents(n, map[string]host.Agent{
				slowPublicID: {Agent: "codex", PaneID: "tmux:%1", Cwd: n.home, AgentStatus: proto.StatusIdle, Title: "live pane"},
			})
			n.mu.Unlock()
			livePass := n.listing().List(context.Background(), false)
			if !slices.ContainsFunc(livePass, func(s proto.Session) bool { return s.SessionID == slowPublicID && s.PaneID == "tmux:%1" }) {
				t.Fatalf("healthy live pane missing: %+v", livePass)
			}

			// 3. Home stalls and the pane disappears.
			seedLiveAgents(n, map[string]host.Agent{})
			release := blockCodexIndexScanFor(t, n, slowHome)
			stalled := n.listing().List(context.Background(), false)
			var sawSlowUnavailable, sawHealthy bool
			for _, r := range stalled {
				if r.SourceThreadID == healthyID && r.Status != proto.StatusUnknown {
					sawHealthy = true
				}
				if r.SessionID == slowPublicID && r.Status == proto.StatusUnknown && r.Title == origTitle &&
					r.Capabilities != nil && !r.Capabilities.Send && !r.Capabilities.Terminal {
					sawSlowUnavailable = true
				}
			}
			if !sawSlowUnavailable || !sawHealthy {
				t.Fatalf("stalled list after pane removal: slowUnavailable=%v healthy=%v rows=%+v", sawSlowUnavailable, sawHealthy, stalled)
			}

			// 4. Home recovers and emits fresh history row again.
			release()
			recovered := n.listing().List(context.Background(), false)
			if !slices.ContainsFunc(recovered, func(r proto.Session) bool {
				return r.SessionID == slowPublicID && r.Status == proto.StatusOffline
			}) {
				t.Fatalf("released home did not recover: %+v", recovered)
			}
		})
	})

	t.Run("history -> live runtime claim -> home stall -> runtime removal", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			n := boundedTestNode(t)
			slowRoot := t.TempDir()
			slowHome := canonicalCodexHome(filepath.Join(slowRoot, ".codex"), n.home)
			const slowID = "f4000000-0000-4000-8000-000000000001"
			writeThread(t, slowRoot, slowID, n.home, "claimed by runtime")
			n.codexPool.Configure(proto.CodexConfig{Homes: []string{slowHome}})
			slowPublicID := codexhome.SourceID(slowHome, slowID, n.codexPool.Inventory().LegacyHome)

			// 1. Observe thread as healthy history.
			initial := n.codexSessions(map[string]bool{})
			if len(initial) != 1 || initial[0].SessionID != slowPublicID {
				t.Fatalf("initial history = %+v", initial)
			}

			// 2. Live runtime claim suppresses the history row on a healthy pass.
			pass := newListRound()
			pass.round().TrackThreads(map[string]runtimewire.CodexThreadClaim{slowID: {Session: "rt-1", Live: true}})
			if rows := (codexCLI{plainCLI{n}}).CodexSessionsIn(map[string]bool{}, pass); len(rows) != 0 {
				t.Fatalf("live runtime claim did not suppress history row: %+v", rows)
			}

			// 3. Home stalls and runtime claim is gone: cached unknown-status row must still appear.
			blockCodexIndexScanFor(t, n, slowHome)
			stalled := n.codexSessions(map[string]bool{})
			if len(stalled) != 1 || stalled[0].SessionID != slowPublicID || stalled[0].Status != proto.StatusUnknown ||
				stalled[0].Title != initial[0].Title {
				t.Fatalf("cached snapshot lost after runtime claim: %+v", stalled)
			}
		})
	})

	t.Run("live-first pane preserved when home stalls and pane drops", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			n := boundedTestNode(t)
			slowRoot := t.TempDir()
			slowHome := canonicalCodexHome(filepath.Join(slowRoot, ".codex"), n.home)
			const slowID = "f5000000-0000-4000-8000-000000000001"
			writeThread(t, slowRoot, slowID, n.home, "live first thread")
			path := codexhistory.RolloutPath(slowHome, slowID)
			n.codexPool.Configure(proto.CodexConfig{Homes: []string{slowHome}})
			slowPublicID := n.codexPool.Register(slowHome, slowID, path)

			// First observation is exclusively as a live pane (never seen as offline history before).
			n.mu.Lock()
			seedLiveAgents(n, map[string]host.Agent{
				slowPublicID: {Agent: "codex", PaneID: "tmux:%2", Cwd: n.home, AgentStatus: proto.StatusIdle, Title: "live pane"},
			})
			n.mu.Unlock()
			first := n.listing().List(context.Background(), false)
			var liveTitle string
			for _, r := range first {
				if r.SessionID == slowPublicID {
					liveTitle = r.Title
				}
			}
			if liveTitle == "" {
				t.Fatalf("live-first row missing: %+v", first)
			}

			// Home stalls and pane drops from the live rows (as after a pane lookup timeout).
			seedLiveAgents(n, map[string]host.Agent{})
			blockCodexIndexScanFor(t, n, slowHome)
			stalled := n.listing().List(context.Background(), false)
			if !slices.ContainsFunc(stalled, func(s proto.Session) bool {
				return s.SessionID == slowPublicID && s.Status == proto.StatusUnknown && s.Title == liveTitle &&
					s.Capabilities != nil && !s.Capabilities.Send && !s.Capabilities.Terminal
			}) {
				t.Fatalf("live-first pane vanished when home stalled and pane dropped: %+v", stalled)
			}
		})
	})
}

// Cold scans invoking sqlite3 can exceed the 100ms per-home cutoff under multi-shard CI; remoteTestNode raises
// the wait budget so healthy fixtures list rows, while boundedTestNode/zero-value index still cut off stalls.
func TestCodexIndexCustomWaitBudgetAllowsSlowHealthyScan(t *testing.T) {
	delay := codexhome.DefaultScanWait + 40*time.Millisecond

	t.Run("remoteTestNode waits for healthy scan slower than codexHomeScanWait", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			n := remoteTestNode(t)
			const id = "f8000000-0000-4000-8000-000000000001"
			writeThread(t, n.home, id, n.home, "slow but healthy")
			home := canonicalCodexHome(n.codexHome(), n.home)
			entered, release := blockCodexGlobsFor(t, n, home, &codexAppDBGlob)
			done := make(chan []proto.Session, 1)
			go func() { done <- n.codexSessions(map[string]bool{}) }()
			<-entered
			synctest.Sleep(delay)
			release()
			rows := <-done
			if !slices.ContainsFunc(rows, func(s proto.Session) bool { return s.SourceThreadID == id }) {
				t.Fatalf("remoteTestNode missed healthy thread after %v scan delay: %+v", delay, rows)
			}
		})
	})

	t.Run("boundedTestNode keeps production codexHomeScanWait cutoff", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			n := boundedTestNode(t)
			const id = "f9000000-0000-4000-8000-000000000001"
			writeThread(t, n.home, id, n.home, "stalled scan")
			home := canonicalCodexHome(n.codexHome(), n.home)
			_, release := blockCodexGlobsFor(t, n, home, &codexAppDBGlob)
			start := time.Now()
			if rows := n.codexSessions(map[string]bool{}); len(rows) != 0 {
				t.Fatalf("boundedTestNode did not cut off blocked scan at production budget: %+v", rows)
			}
			if took := time.Since(start); took != codexhome.DefaultScanWait {
				t.Fatalf("boundedTestNode waited %v for the blocked scan, want %v", took, codexhome.DefaultScanWait)
			}
			release()
			rows := n.codexSessions(map[string]bool{})
			if !slices.ContainsFunc(rows, func(s proto.Session) bool { return s.SourceThreadID == id }) {
				t.Fatalf("released bounded home did not recover: %+v", rows)
			}
		})
	})
}

// A turn that starts while a list waits for the home's scan runs in that list's row: the status is taken after the wait.
func TestCodexPaneTakesItsStatusAfterTheHomeWait(t *testing.T) {
	// A real app-server connection needs the network poller.
	n := remoteTestNode(t)
	const id = "fa000000-0000-4000-8000-000000000001"
	writeThread(t, n.home, id, n.home, "a turn to come")
	home := canonicalCodexHome(n.codexHome(), n.home)
	owner := fixtureOwner(t, n, home, "live", id, true)
	n.codexPool.Register(home, id, "")
	seedLiveAgent(n, id, host.Agent{Agent: "codex", PaneID: "w1:p1", Cwd: n.home, AgentStatus: proto.StatusIdle})
	// Reading the thread from the fixture may have populated a fresh rollout cache.
	codexhistory.Expire(home, true)
	n.codexPool.Index().Invalidate(home)
	entered, release := holdCodexGlobs(t, home, nil, &codexAppDBGlob)
	done := make(chan []proto.Session, 1)
	go func() { done <- n.listing().List(context.Background(), false) }()
	<-entered
	fixtureTurn(owner, id, "turn")
	if _, thread, err := n.codexPool.Owner(id); err != nil || thread.Status() != proto.StatusWorking {
		release()
		t.Fatalf("turn not active at publication: %s, %v", thread.Status(), err)
	}
	release()
	if rows := <-done; len(rows) != 1 || rows[0].Status != proto.StatusWorking {
		t.Fatalf("the turn started during the wait does not run in the row: %+v", rows)
	}

}

// A bounded history scan may be unavailable while the app-server reports the current turn; history I/O must not mark it unknown.
func TestCodexUnavailableHomeUsesConnectedOwnerStatus(t *testing.T) {
	// A real app-server connection needs the network poller.
	n := boundedTestNode(t)
	const id = "aabb0000-0000-4000-8000-000000000001"
	writeThread(t, n.home, id, n.home, "Live thread")
	initial := n.codexSessions(map[string]bool{})
	if len(initial) != 1 {
		t.Fatalf("initial rows = %d", len(initial))
	}
	home := canonicalCodexHome(n.codexHome(), n.home)
	owner := fixtureOwner(t, n, home, "live", id, true)
	fixtureTurn(owner, id, "turn")
	last, _ := n.codexPool.LastRow(id)
	last.Branch, last.ContextTokens, last.ContextWindow, last.Rev = "feature", 321, 1000, 7
	last.Capabilities = &proto.SessionCapabilities{Read: true, Send: true, Terminal: true, Approve: true, Interrupt: true, Attach: true, Model: proto.Bool(true)}
	fixtureList(n, last)

	n.codexPool.Index().Invalidate(home)

	defer fillHomeScanSlotsForTest()()
	check := func(want string) {
		t.Helper()
		rows := n.codexSessions(map[string]bool{})
		if len(rows) != 1 || rows[0].Status != want {
			t.Fatalf("unavailable history with live owner: rows=%+v, want status %s", rows, want)
		}
		row := rows[0]
		if row.Branch != "feature" || row.ContextTokens != 321 || row.ContextWindow != 1000 || row.Rev != 7 {
			t.Fatal("a scan gap discarded the last observed display metadata")
		}
		if row.Capabilities == nil || row.Capabilities.Terminal {
			t.Fatal("history unavailability must not restore a cached terminal capability")
		}
		thread := owner.LoadedThreads()[id]
		caps := row.Capabilities
		if want == proto.StatusUnknown {
			if caps.Read || caps.Send || caps.Approve || caps.Interrupt || caps.Attach || (caps.Model != nil && *caps.Model) {
				t.Fatal("unconfirmed ownership restored cached controls")
			}
		} else if !caps.Read || caps.Send != (thread.Parent() == "") || caps.Attach != (thread.Parent() == "") ||
			caps.Approve != thread.Joined() || caps.Interrupt != (thread.Turn() != "" && thread.Parent() == "") ||
			row.SourceKind != "codex_app_server" || row.SourceInstanceID != "live" {
			t.Fatal("a scan gap changed the connected owner's source or live operation policy")
		}
	}
	for _, status := range []string{proto.StatusWorking, proto.StatusBlocked, proto.StatusDone, proto.StatusIdle} {
		if status == proto.StatusIdle {
			fixtureEvent(owner, id, "thread/archived", map[string]any{})
			fixtureEvent(owner, id, "thread/unarchived", map[string]any{})
		} else {
			fixtureStatus(owner, id, status)
		}
		check(status)
	}
	fixtureDisconnect(owner)
	owner = fixtureLoaded(t, n, home, "live", id, map[string]any{"parentThreadId": "parent"})
	fixtureEvent(owner, id, "thread/archived", map[string]any{})
	fixtureEvent(owner, id, "thread/unarchived", map[string]any{})
	check(proto.StatusIdle)
	fixtureDisconnect(owner)
	check(proto.StatusUnknown)
	owner = fixtureOwner(t, n, home, "live", id, false)
	fixtureOwner(t, n, home, "other", id, false)
	check(proto.StatusUnknown) // ambiguous owners must not supply an asserted live status

}

func blockCodexIndexScanFor(t *testing.T, n *Node, home string) func() {
	t.Helper()
	index := n.codexPool.Index()
	index.Invalidate(home)
	entered := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() {
		close(release)
		synctest.Wait()
	})
	t.Cleanup(unblock)
	index.Available(home, time.Time{}, func() (time.Duration, bool) {
		close(entered)
		<-release
		return 0, false
	})
	<-entered
	// These ownership tests exercise a home that stays unavailable past the list grace period.
	synctest.Sleep(codexhome.DefaultGrace)
	return unblock
}

func TestCodexBlockedHomeDoesNotStallSessionListLinkCodexSides(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := boundedTestNode(t)
		slowRoot := t.TempDir()
		slowHome := canonicalCodexHome(filepath.Join(slowRoot, ".codex"), n.home)
		const slowID = "f1000000-0000-4000-8000-000000000001"
		const healthyID = "f1000000-0000-4000-8000-000000000002"
		writeThread(t, slowRoot, slowID, n.home, "blocked home")
		writeThread(t, n.home, healthyID, n.home, "healthy home")
		n.codexPool.Configure(proto.CodexConfig{Homes: []string{slowHome}})
		// Simulate an OS folder-permission block on open(slowHome) inside codexAppDBPath.
		blockCodexGlobsFor(t, n, slowHome, &codexAppDBGlob)

		rows := n.listing().List(context.Background(), false)
		if !slices.ContainsFunc(rows, func(s proto.Session) bool { return s.SourceThreadID == healthyID }) {
			t.Fatalf("sessionList missed healthy thread while another home blocked App DB glob: %+v", rows)
		}

		// Subsequent sessionList passes must return promptly without waiting on the still-blocked home.
		start := time.Now()
		rows = n.listing().List(context.Background(), false)
		if !slices.ContainsFunc(rows, func(s proto.Session) bool { return s.SourceThreadID == healthyID }) {
			t.Fatalf("second sessionList missed healthy thread: %+v", rows)
		}
		if took := time.Since(start); took != 0 {
			t.Fatalf("second sessionList stalled on already-blocked home for %v", took)
		}
	})
}

func TestCodexBlockedHomeDoesNotStallDesktopWorkspaces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := boundedTestNode(t)
		n.home = resolved(t, n.home)
		n.dir = filepath.Join(n.home, ".persona")
		projectRoot := filepath.Join(n.home, "proj")
		if err := os.MkdirAll(projectRoot, 0o700); err != nil {
			t.Fatal(err)
		}
		desktopCatalogJSON(t, filepath.Join(n.codexHome(), appdb.GlobalStateJSONName), map[string]any{
			"local-projects": map[string]appdb.CodexAppProject{"p1": appdb.NewCodexAppProject("Healthy Project", []string{projectRoot})},
		})
		slowRoot := t.TempDir()
		slowHome := canonicalCodexHome(filepath.Join(slowRoot, ".codex"), n.home)
		if err := os.MkdirAll(slowHome, 0o700); err != nil {
			t.Fatal(err)
		}
		n.codexPool.Configure(proto.CodexConfig{Homes: []string{slowHome}})
		blockCodexGlobsFor(t, n, slowHome, &codexAppDBGlob)
		rows, sources, _ := n.desktopWorkspace().Workspaces()
		if sources != 1 || !slices.ContainsFunc(rows, func(w proto.Workspace) bool { return w.Title == "Healthy Project" }) {
			t.Fatalf("desktopWorkspaces missed healthy project: sources=%d rows=%+v", sources, rows)
		}
	})
}

func TestCodexBlockedHomeDoesNotStallUsageWindows(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := boundedTestNode(t)
		now := time.Now().UTC()
		resetAt := now.Add(2 * time.Hour).Unix()
		rolloutDir := filepath.Join(n.codexHome(), "sessions", now.Format("2006"), now.Format("01"), now.Format("02"))
		if err := os.MkdirAll(rolloutDir, 0o700); err != nil {
			t.Fatal(err)
		}
		line := `{"timestamp":"` + now.Format(time.RFC3339) + `","type":"event_msg","payload":{"type":"token_count","rate_limits":{"plan_type":"plus","primary":{"used_percent":42,"window_minutes":300,"resets_at":` + strconv.FormatInt(resetAt, 10) + `}}}}` + "\n"
		if err := os.WriteFile(filepath.Join(rolloutDir, "rollout-2026-12-03T00-00-00-f2000000-0000-4000-8000-000000000001.jsonl"), []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		slowRoot := t.TempDir()
		slowHome := canonicalCodexHome(filepath.Join(slowRoot, ".codex"), n.home)
		if err := os.MkdirAll(slowHome, 0o700); err != nil {
			t.Fatal(err)
		}
		n.codexPool.Configure(proto.CodexConfig{Homes: []string{slowHome}})
		blockCodexGlobsFor(t, n, slowHome, &codexAppDBGlob)

		snap := n.quotaWindows().Snapshot()
		if !slices.ContainsFunc(snap.Accounts, func(a proto.UsageNodeAccount) bool { return a.Provider == "codex" && len(a.Windows) == 1 }) {
			t.Fatalf("usageSnapshot missed healthy Codex usage: %+v", snap)
		}
	})
}

func TestUsageCodexHomesSkipsBlockedHomeBeforeRealPath(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := boundedTestNode(t)
		if err := os.MkdirAll(n.codexHome(), 0o700); err != nil {
			t.Fatal(err)
		}
		slowRoot := t.TempDir()
		slowHome := canonicalCodexHome(filepath.Join(slowRoot, ".codex"), n.home)
		if err := os.MkdirAll(slowHome, 0o700); err != nil {
			t.Fatal(err)
		}
		n.codexPool.Configure(proto.CodexConfig{Homes: []string{slowHome}})
		blockCodexGlobsFor(t, n, slowHome, &codexAppDBGlob)

		homes := n.usageCodexHomesReadable()
		if !slices.Contains(homes, n.codexHome()) {
			t.Errorf("default home missing: %v", homes)
		}
		if slices.Contains(homes, slowHome) {
			t.Errorf("blocked home kept before realpath resolution: %v", homes)
		}
	})
}

func TestCodexBlockedHomeDoesNotStallOldTranscriptAndHistory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := boundedTestNode(t)
		slowRoot, fastRoot := t.TempDir(), t.TempDir()
		slowHome := canonicalCodexHome(filepath.Join(slowRoot, ".codex"), n.home)
		fastHome := canonicalCodexHome(filepath.Join(fastRoot, ".codex"), n.home)
		const slowRaw = "f3000000-0000-4000-8000-000000000001"
		const fastRaw = "f3000000-0000-4000-8000-000000000002"
		const recentRaw = "f3000000-0000-4000-8000-000000000003"
		now := time.Now()
		oldTime := now.AddDate(0, 0, -30)
		writeRollout(t, slowRoot, slowRaw, n.home, oldTime, oldTime)
		writeRollout(t, fastRoot, fastRaw, n.home, oldTime, oldTime)
		writeThread(t, fastRoot, recentRaw, n.home, "recent history")
		if err := os.Chtimes(codexhistory.RolloutPath(fastHome, recentRaw), now, now); err != nil {
			t.Fatal(err)
		}
		n.codexPool.Configure(proto.CodexConfig{Homes: []string{slowHome, fastHome}})

		legacy := n.codexPool.Inventory().LegacyHome
		slowID := codexhome.SourceID(slowHome, slowRaw, legacy)
		fastID := codexhome.SourceID(fastHome, fastRaw, legacy)
		wantFast := codexhistory.RolloutPath(fastHome, fastRaw)
		wantSlow := codexhistory.RolloutPath(slowHome, slowRaw)

		_, unblock := blockCodexGlobsFor(t, n, slowHome, &codexTranscriptGlob, &codexAppDBGlob)
		if got := n.oldCodexTranscriptIn(fastID, nil); got != wantFast {
			t.Fatalf("oldCodexTranscript(fast) = %q, want %q", got, wantFast)
		}

		// A lookup that skipped the blocked home must not poison the negative cache for slowID.
		if got := n.oldCodexTranscriptIn(slowID, nil); got != "" {
			t.Fatalf("oldCodexTranscript(slow while blocked) = %q, want empty", got)
		}

		var query historywire.Query
		query.Since = time.Now().Add(-time.Hour)
		query.Until = time.Now().Add(time.Hour)
		if rows, err := (codexCLI{plainCLI{n}}).CodexHistory(t.Context(), query, false); err != nil || len(rows) == 0 {
			t.Fatalf("codexHistory returned rows=%d err=%v while another home was blocked", len(rows), err)
		}

		// Once unblocked, slowID resolves immediately without waiting for a negative cache TTL.
		unblock()
		if got := n.oldCodexTranscriptIn(slowID, nil); got != wantSlow {
			t.Fatalf("oldCodexTranscript(slow after unblock) = %q, want %q", got, wantSlow)
		}
	})
}

func TestCodexListKeepsJoinedPaneWithAbsentHome(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	n, _, _, _ := daemonPane(t)
	joinPane(t, n)
	home := n.codexHomeOf(remoteRaw)
	if ok, absent := n.codexHomeStatus(home, time.Now().Add(n.CodexHomeListBudget())); !ok || !absent {
		t.Fatalf("home status = (%t, %t), want a confirmed absent home", ok, absent)
	}
	pass := newListRound()
	rows := n.BuildRows(t.Context(), false, pass)
	row := requireCodexSession(t, rows, remoteRaw)
	if row.Status != proto.StatusIdle || row.CodexRoute != codexdaemon.RouteAppServer || row.PaneID != "w1:p1" || !row.Capabilities.Terminal {
		t.Fatalf("joined pane lost its live status or controls: %+v", row)
	}
	if pass.rolloutFacts().reads().HomeUnavailable(home) {
		t.Fatal("the list marked a confirmed absent home unavailable")
	}
}

func TestCodexAbsentNonDefaultHomeBacksOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := boundedTestNode(t)
		missing := filepath.Join(t.TempDir(), "vanished-codex-home")
		if got := n.codexAbsentBackoff(n.codexHome(), 5); got != time.Second {
			t.Fatalf("default home absent backoff = %v, want 1s", got)
		}
		if got := n.codexAbsentBackoff(missing, 1); got != time.Second {
			t.Fatalf("miss 1 backoff = %v, want 1s", got)
		}
		if got := n.codexAbsentBackoff(missing, 2); got != 5*time.Second {
			t.Fatalf("miss 2 backoff = %v, want 5s", got)
		}
		if got := n.codexAbsentBackoff(missing, 3); got != 15*time.Second {
			t.Fatalf("miss 3 backoff = %v, want 15s", got)
		}
		if got := n.codexAbsentBackoff(missing, 4); got != 60*time.Second {
			t.Fatalf("miss 4 backoff = %v, want 60s", got)
		}

		deadline := time.Now().Add(time.Second)
		ok, absent := n.codexHomeStatus(missing, deadline)
		if !ok || !absent {
			t.Fatalf("first status of missing home = (ok=%v, absent=%v), want (true, true)", ok, absent)
		}
		if n.CodexHomeReadable(missing, deadline) {
			t.Fatal("CodexHomeReadable returned true for an absent home")
		}
		if err := os.MkdirAll(missing, 0o700); err != nil {
			t.Fatal(err)
		}
		n.codexPool.Index().Invalidate(missing)
		if !n.CodexHomeReadable(missing, time.Now().Add(time.Second)) {
			t.Fatal("CodexHomeReadable stayed false after directory appeared")
		}
	})
}
