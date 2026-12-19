package node

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The opt-in main/leads-only switch changes only the proactive idle backstop for one-off Assistant
// conversations: main and direction leads keep it, task Agents keep their own thresholds, and the
// pre-input/warm trigger keeps firing for ordinary Assistant chats.
func TestAgyIdleCompactMainLeadsOnlyGate(t *testing.T) {
	base := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	n, host, _ := runtimeCompactFixture(t)
	clock := setAgyIdleClock(n, base)
	h := n.runtimes.ownerOf(runtimeCompactTestID)
	assistantCwd := filepath.Join(n.home, ".persona", "assistant")
	mainID := runtimeCompactTestID
	leadID := "agy-66666666-7777-8888-9999-aaaaaaaaaaaa"
	ordinaryID := "agy-55555555-6666-7777-8888-bbbbbbbbbbbb"
	taskID := "agy-88888888-9999-aaaa-bbbb-cccccccccccc"
	projectCwd := filepath.Join(n.home, "proj")

	n.state.put(mainID, sessionState{Launcher: "agy", Cwd: assistantCwd, IsMain: true})
	n.state.put(leadID, sessionState{Launcher: "agy", Cwd: assistantCwd, RuntimeAssistant: true, IsLeader: true})
	n.state.put(ordinaryID, sessionState{Launcher: "agy", Cwd: assistantCwd, RuntimeAssistant: true})
	n.state.put(taskID, sessionState{Launcher: "agy", Cwd: projectCwd})

	mainRow := proto.Session{SessionID: mainID, Cwd: assistantCwd, Status: proto.StatusDone, Rev: 1, ContextTokens: 160_000, UpdatedAt: base}
	leadRow := proto.Session{SessionID: leadID, Cwd: assistantCwd, Status: proto.StatusDone, Rev: 1, ContextTokens: 160_000, UpdatedAt: base}
	ordinaryRow := proto.Session{SessionID: ordinaryID, Cwd: assistantCwd, Status: proto.StatusDone, Rev: 1, ContextTokens: 160_000, UpdatedAt: base}
	taskRow := proto.Session{SessionID: taskID, Cwd: projectCwd, Status: proto.StatusDone, Rev: 1, ContextTokens: 210_000, UpdatedAt: base}
	pushAgyRow(t, n, host, mainRow, leadRow, ordinaryRow, taskRow)

	configure := func(on bool) {
		t.Helper()
		p := assistantwire.AgyIdleCompaction{
			Enabled: true, IdleMinutes: 10, ContextTokens: 200_000,
			AssistantIdleMinutes: 15, AssistantContextTokens: 150_000,
			MainCompactWindow:      400_000,
			MainCompactSessions:    []string{mainID, leadID},
			AssistantMainLeadsOnly: on,
		}
		n.setAgyIdleCompaction(p)
	}

	// Default (switch off): every Assistant conversation crosses the idle backstop.
	configure(false)
	clock.set(base.Add(16 * time.Minute))
	for _, tc := range []struct {
		name string
		row  proto.Session
		want bool
	}{
		{"main", mainRow, true},
		{"lead", leadRow, true},
		{"ordinary assistant", ordinaryRow, true},
		{"task agent", taskRow, true},
	} {
		if _, ready := agyIdleReadyNow(n, h, tc.row, clock.get()); ready != tc.want {
			t.Fatalf("switch off %s ready=%v want %v", tc.name, ready, tc.want)
		}
	}

	// Switch on: only main and leads keep the long-idle backstop; the ordinary assistant chat does not.
	configure(true)
	if _, ready := agyIdleReadyNow(n, h, mainRow, clock.get()); !ready {
		t.Fatal("main must keep idle compaction under main/leads-only")
	}
	if _, ready := agyIdleReadyNow(n, h, leadRow, clock.get()); !ready {
		t.Fatal("lead must keep idle compaction under main/leads-only")
	}
	if _, ready := agyIdleReadyNow(n, h, ordinaryRow, clock.get()); ready {
		t.Fatal("ordinary assistant chat must skip the idle backstop under main/leads-only")
	}
	if _, ready := agyIdleReadyNow(n, h, taskRow, clock.get()); !ready {
		t.Fatal("task Agent must keep its own idle compaction under main/leads-only")
	}

	// The pre-input path (proactive == false) still compacts an ordinary chat at the warm window when a new message
	// arrives: the anti-overflow send-time compaction is deliberately unchanged.
	limits := n.agyIdleLimits(n.agyIdleCompactionPolicy(), ordinaryID, true)
	if !limits.idleBackstopOff || limits.warmTokens != 400_000 {
		t.Fatalf("ordinary limits = %+v, want backstop off with warm window 400000", limits)
	}
	warmRow := ordinaryRow
	warmRow.ContextTokens = 400_000
	warmRow.UpdatedAt = clock.get().Add(-time.Minute)
	match := n.agyIdleReady(h, warmRow, limits, clock.get(), false)
	if match.threshold == 0 || !match.warm {
		t.Fatalf("pre-input warm compaction must stay available for ordinary chats, match=%+v", match)
	}

	// Main/lead limits never carry the backstop suppression.
	for _, id := range []string{mainID, leadID} {
		l := n.agyIdleLimits(n.agyIdleCompactionPolicy(), id, false)
		if l.idleBackstopOff {
			t.Fatalf("%s must not be backstop-suppressed", id)
		}
	}
}

// The suppression predicate is manager-attestation based: main/leader/task sessions are never suppressed, an ordinary
// assistant record is only when the node policy carries the switch.
func TestIdleReleaseCompactionSuppressedPredicate(t *testing.T) {
	n := assistantNode(t)
	id := "11111111-1111-4111-8111-111111111111"
	n.state.put(id, sessionState{})
	if n.idleReleaseCompactionSuppressed(id) {
		t.Fatal("switch absent must not suppress")
	}
	n.setAgyIdleCompaction(assistantwire.AgyIdleCompaction{AssistantMainLeadsOnly: true})
	if !n.idleReleaseCompactionSuppressed(id) {
		t.Fatal("ordinary session must be suppressed with the switch on")
	}
	n.state.put(id, sessionState{IsMain: true})
	if n.idleReleaseCompactionSuppressed(id) {
		t.Fatal("main must not be suppressed")
	}
	n.state.put(id, sessionState{IsLeader: true})
	if n.idleReleaseCompactionSuppressed(id) {
		t.Fatal("leader must not be suppressed")
	}
	n.state.put(id, sessionState{TaskID: "task-1"})
	if n.idleReleaseCompactionSuppressed(id) {
		t.Fatal("task Agent must not be suppressed")
	}
	n.state.put(id, sessionState{IsLeader: true, TaskID: "task-1"})
	if n.idleReleaseCompactionSuppressed(id) {
		t.Fatal("leader with a task id must not be suppressed")
	}
}
