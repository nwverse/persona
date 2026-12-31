package codexhome_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
)

func TestPaneTrackerNewPaneRolloutGuardAndQuickRestart(t *testing.T) {
	var tracker codexhome.PaneTracker
	t0 := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

	prePane := host.Agent{Agent: "codex", PaneID: "orca:t1:p1", ForegroundPID: 1001}
	// First scan at node startup: prePane gets zero appearedAt; idlePane has a stale binding.
	restarted, left := tracker.Observe(
		[]host.Agent{prePane},
		map[string]string{"orca:t1:p1": "old-pre", "orca:t2:p1": "stale-closed"},
		func(string) bool { return false },
		func(a host.Agent) (int, string) { return a.ForegroundPID, "" },
		nil,
		t0,
	)
	if len(restarted) != 0 || len(left) != 0 {
		t.Fatalf("first scan reported restart/left: %v %v", restarted, left)
	}
	if !tracker.AllowRolloutGuess("orca:t1:p1", t0.Add(-time.Hour)) {
		t.Fatal("pre-existing pane must allow older rollouts")
	}

	// Second scan: a new Codex appears in orca:t2:p1 (which had stale-closed binding) and in orca:t3:p1.
	t1 := t0.Add(5 * time.Second)
	newPane := host.Agent{Agent: "codex", PaneID: "orca:t3:p1", ForegroundPID: 2001}
	reopenedPane := host.Agent{Agent: "codex", PaneID: "orca:t2:p1", ForegroundPID: 2002}
	restarted, left = tracker.Observe(
		[]host.Agent{prePane, newPane, reopenedPane},
		map[string]string{"orca:t1:p1": "old-pre", "orca:t2:p1": "stale-closed"},
		func(string) bool { return false },
		func(a host.Agent) (int, string) { return a.ForegroundPID, "" },
		nil,
		t1,
	)
	if len(left) != 0 || !restarted["orca:t2:p1"] || restarted["orca:t1:p1"] || restarted["orca:t3:p1"] {
		t.Fatalf("unexpected restart/left on scan 2: restarted=%v left=%v", restarted, left)
	}
	if tracker.AllowRolloutGuess("orca:t3:p1", t1.Add(-time.Second)) {
		t.Fatal("new Codex pane allowed guessing rollout written before pane appeared")
	}
	if !tracker.AllowRolloutGuess("orca:t3:p1", t1) || !tracker.AllowRolloutGuess("orca:t3:p1", t1.Add(time.Second)) {
		t.Fatal("new Codex pane rejected rollout written after pane appeared")
	}

	// Third scan: Codex restarts quickly in orca:t1:p1 (different PID, never absent between scans).
	t2 := t1.Add(2 * time.Second)
	restartedPre := host.Agent{Agent: "codex", PaneID: "orca:t1:p1", ForegroundPID: 3001}
	restarted, left = tracker.Observe(
		[]host.Agent{restartedPre, newPane},
		map[string]string{"orca:t1:p1": "old-pre"},
		func(string) bool { return false },
		func(a host.Agent) (int, string) { return a.ForegroundPID, "" },
		nil,
		t2,
	)
	if !restarted["orca:t1:p1"] {
		t.Fatalf("quick restart in same pane was not detected: %v", restarted)
	}
	if len(left) != 1 || left[0] != "orca:t2:p1" {
		t.Fatalf("expected orca:t2:p1 in left, got %v", left)
	}
	if tracker.AllowRolloutGuess("orca:t1:p1", t2.Add(-time.Millisecond)) {
		t.Fatal("quickly restarted Codex pane allowed guessing rollout from before restart")
	}
	if !tracker.AllowRolloutGuess("orca:t1:p1", t2) {
		t.Fatal("quickly restarted Codex pane rejected its own new rollout")
	}

	// Fourth scan: reported session ID clears to empty (quick restart without PID visibility).
	t3 := t2.Add(2 * time.Second)
	namedPane := host.Agent{Agent: "codex", PaneID: "w1:p5", AgentSession: &host.AgentSession{Kind: "id", Value: "thread-1"}}
	tracker.Observe([]host.Agent{namedPane}, nil, nil, nil, nil, t3)
	t4 := t3.Add(2 * time.Second)
	clearedPane := host.Agent{Agent: "codex", PaneID: "w1:p5"}
	restarted, _ = tracker.Observe([]host.Agent{clearedPane}, map[string]string{"w1:p5": "thread-1"}, nil, nil, nil, t4)
	if !restarted["w1:p5"] {
		t.Fatal("reported session drop did not trigger quick-restart detection")
	}

	// Guessed rows tracking.
	tracker.SetGuessed(map[string]string{"orca:t3:p1": "thread-guess"})
	if !tracker.IsGuessed("orca:t3:p1", "thread-guess") || tracker.IsGuessed("orca:t3:p1", "other") {
		t.Fatal("IsGuessed returned unexpected result")
	}
}
