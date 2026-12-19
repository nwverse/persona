package node

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Open/closed switch x main/lead/ordinary/task rows for the AGY proactive idle backstop.
func TestAgyIdleCompactMainLeadsOnlyGate(t *testing.T) {
	base := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	n, host, _ := runtimeCompactFixture(t)
	clock := setAgyIdleClock(n, base)
	h := n.runtimes.ownerOf(runtimeCompactTestID)
	cwd := filepath.Join(n.home, ".persona", "assistant")
	mainID := runtimeCompactTestID
	leadID := "agy-66666666-7777-8888-9999-aaaaaaaaaaaa"
	sideID := "agy-55555555-6666-7777-8888-bbbbbbbbbbbb"
	taskID := "agy-88888888-9999-aaaa-bbbb-cccccccccccc"
	proj := filepath.Join(n.home, "proj")
	n.state.put(mainID, sessionState{Launcher: "agy", Cwd: cwd, IsMain: true})
	n.state.put(leadID, sessionState{Launcher: "agy", Cwd: cwd, RuntimeAssistant: true, IsLeader: true})
	n.state.put(sideID, sessionState{Launcher: "agy", Cwd: cwd, RuntimeAssistant: true})
	n.state.put(taskID, sessionState{Launcher: "agy", Cwd: proj})
	mk := func(id, dir string, tokens int32) proto.Session {
		return proto.Session{SessionID: id, Cwd: dir, Status: proto.StatusDone, Rev: 1, ContextTokens: tokens, UpdatedAt: base}
	}
	mainRow, leadRow, sideRow, taskRow := mk(mainID, cwd, 160_000), mk(leadID, cwd, 160_000), mk(sideID, cwd, 160_000), mk(taskID, proj, 210_000)
	pushAgyRow(t, n, host, mainRow, leadRow, sideRow, taskRow)
	cfg := func(on bool) assistantwire.AgyIdleCompaction {
		return assistantwire.AgyIdleCompaction{Enabled: true, IdleMinutes: 10, ContextTokens: 200_000,
			AssistantIdleMinutes: 15, AssistantContextTokens: 150_000, MainCompactWindow: 400_000,
			MainCompactSessions: []string{mainID, leadID}, AssistantMainLeadsOnly: on}
	}
	clock.set(base.Add(16 * time.Minute))
	n.setAgyIdleCompaction(cfg(false))
	for _, tc := range []struct {
		name string
		row  proto.Session
	}{
		{"main", mainRow}, {"lead", leadRow}, {"ordinary", sideRow}, {"task", taskRow},
	} {
		if _, ready := agyIdleReadyNow(n, h, tc.row, clock.get()); !ready {
			t.Fatalf("switch off %s must be ready", tc.name)
		}
	}
	n.setAgyIdleCompaction(cfg(true))
	want := map[string]bool{"main": true, "lead": true, "ordinary": false, "task": true}
	for _, tc := range []struct {
		name string
		row  proto.Session
	}{
		{"main", mainRow}, {"lead", leadRow}, {"ordinary", sideRow}, {"task", taskRow},
	} {
		_, ready := agyIdleReadyNow(n, h, tc.row, clock.get())
		if ready != want[tc.name] {
			t.Fatalf("switch on %s ready=%v want %v", tc.name, ready, want[tc.name])
		}
	}
	limits := n.agyIdleLimits(n.agyIdleCompactionPolicy(), sideID, true)
	if !limits.skipIdleBackstop || limits.warmTokens != 400_000 {
		t.Fatalf("ordinary limits=%+v want skipped backstop + warm window", limits)
	}
	warm := sideRow
	warm.ContextTokens = 400_000
	warm.UpdatedAt = clock.get().Add(-time.Minute)
	if m := n.agyIdleReady(h, warm, limits, clock.get(), false); m.threshold == 0 || !m.warm {
		t.Fatalf("pre-input warm compaction must survive, match=%+v", m)
	}
}

func TestIdleReleaseCompactionSuppressedPredicate(t *testing.T) {
	n := assistantNode(t)
	id := "11111111-1111-4111-8111-111111111111"
	n.state.put(id, sessionState{})
	if n.idleReleaseCompactionSuppressed(id) {
		t.Fatal("switch absent must not suppress")
	}
	n.setAgyIdleCompaction(assistantwire.AgyIdleCompaction{AssistantMainLeadsOnly: true})
	if !n.idleReleaseCompactionSuppressed(id) {
		t.Fatal("ordinary session suppressed with switch on")
	}
	for _, st := range []sessionState{{IsMain: true}, {IsLeader: true}, {TaskID: "t1"}} {
		n.state.put(id, st)
		if n.idleReleaseCompactionSuppressed(id) {
			t.Fatalf("%+v must not be suppressed", st)
		}
	}
}

// Claude release sweep: switch on releases an ordinary high-context chat without /compact while main/leader/task
// still compact; switch off preserves the historical compact-before-release for the ordinary chat.
func TestSweepIdleReleaseMainLeadsOnly(t *testing.T) {
	known := assistantwire.DeliveryProfile()
	cases := []struct {
		name         string
		on           bool
		st           sessionState
		wantCompact  bool
		wantReleased bool
	}{
		{"on main", true, sessionState{IsMain: true, CompactProfile: known}, true, false},
		{"on leader", true, sessionState{IsLeader: true, CompactProfile: known}, true, false},
		{"on ordinary released", true, sessionState{CompactProfile: known}, false, true},
		{"on task", true, sessionState{TaskID: "t9", CompactProfile: known}, true, false},
		{"off ordinary compacts", false, sessionState{CompactProfile: known}, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			n, p, sink := idleCompactFixture(t)
			if tc.on {
				n.setAgyIdleCompaction(assistantwire.AgyIdleCompaction{AssistantMainLeadsOnly: true})
			}
			n.state.put(p.id, tc.st)
			p.mu.Lock()
			p.lastActive = time.Now().Add(-(assistantIdleTimeout + time.Minute))
			p.compactIdleAt, p.context = 100_000, 200_000
			p.mu.Unlock()
			n.sweepAssistants()
			compacted := strings.Contains(sink.String(), `"/compact"`)
			n.mu.Lock()
			kept := n.processes.Session(p.id) == p
			n.mu.Unlock()
			if compacted != tc.wantCompact {
				t.Fatalf("compacted=%v want %v sink=%s", compacted, tc.wantCompact, sink.String())
			}
			if tc.wantReleased && kept {
				t.Fatal("ordinary chat should be released, process still registered")
			}
			if tc.wantCompact && !kept {
				t.Fatal("compacting process must stay registered")
			}
		})
	}
}
