package assistant

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
)

func TestSpareNeedsASelectedClaudeProfile(t *testing.T) {
	dir := t.TempDir()
	var o Owner
	s := Seat{owner: &o}
	p := newProcess(agentexec.ProcessStart{ID: "spare", Agent: "claude", Launcher: "claude", Cwd: dir, Born: time.Now()})
	if !o.KeepSpare(p) {
		t.Fatal("failed to keep the spare")
	}
	facts := agentexec.SpareNeed{Launcher: "claude", Cwd: dir}
	other := t.TempDir()
	for _, selected := range []*string{nil, &other} {
		need := o.SpareNeed(p, dir, selected, facts)
		if p.Fits(need, SpareMaxAge) || s.AdoptSpare(p, false, need, modelswitch.Execution{}) != nil || o.Spare() != p {
			t.Fatal("an unresolved or different profile claimed the default spare")
		}
	}
	selected := (Profiles{}).ConfigDir("claude", "default")
	if selected != "" {
		t.Fatalf("default profile path = %q", selected)
	}
	need := o.SpareNeed(p, dir, &selected, facts)
	if !p.Fits(need, SpareMaxAge) || s.AdoptSpare(p, false, need, modelswitch.Execution{}) != p || o.Session("spare") != p || o.Spare() != nil {
		t.Fatal("the selected default profile did not take its matching spare")
	}
}

func TestLateSpareInspectionCannotTakeAReplacement(t *testing.T) {
	var o Owner
	s := Seat{owner: &o}
	start := agentexec.ProcessStart{ID: "spare", Agent: "codex", Launcher: "codex", Born: time.Now()}
	old, next := newProcess(start), newProcess(start)
	if !o.KeepSpare(old) || o.TakeSpare() != old || !o.KeepSpare(next) {
		t.Fatal("failed to replace the spare")
	}
	for _, stale := range []bool{true, false} {
		if s.AdoptSpare(old, stale, agentexec.SpareNeed{Launcher: "codex"}, modelswitch.Execution{}) != nil || o.Spare() != next || next.Stopped() || o.Session("spare") != nil {
			t.Fatalf("late catalog result (stale %t) disturbed the new spare", stale)
		}
	}
}
