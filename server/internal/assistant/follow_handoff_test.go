package assistant

import (
	"testing"
	"time"
)

func TestFollowHandoffsHoldAFailedTargetForAWhile(t *testing.T) {
	var f followHandoffs
	now := time.Unix(1000, 0)
	if f.held("s", "codex", now) {
		t.Fatal("held before any failure")
	}
	f.note("s", "codex", now, true)
	if !f.held("s", "codex", now.Add(followHandoffRetry-time.Second)) {
		t.Fatal("a failed handoff is tried again at once")
	}
	if f.held("s", "claude", now) {
		t.Fatal("another target is held back too")
	}
	if f.held("s", "codex", now.Add(followHandoffRetry)) {
		t.Fatal("held past the retry window")
	}
	f.note("s", "codex", now, false)
	if f.held("s", "codex", now) {
		t.Fatal("a success did not forget the failure")
	}
}

func TestFollowHandoffIsOffByDefault(t *testing.T) {
	var v Settings
	if v.FollowDefaultsAcrossAgents != nil {
		t.Fatal("follow_defaults_across_agents is set by default")
	}
}
