package steerrest

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAtRest(t *testing.T) {
	for _, status := range []string{proto.StatusIdle, proto.StatusDone, proto.StatusInterrupted, proto.StatusOffline} {
		if !AtRest(status) {
			t.Errorf("AtRest(%q) = false, want true", status)
		}
	}
	for _, status := range []string{proto.StatusWorking, proto.StatusBlocked, proto.StatusUnknown, "starting", ""} {
		if AtRest(status) {
			t.Errorf("AtRest(%q) = true, want false", status)
		}
	}
}

func TestInterruptedResult(t *testing.T) {
	for _, text := range []string{
		"[Request interrupted by user]",
		"Request interrupted by user",
		"request was aborted",
		"Aborted by User",
		"user aborted the turn",
	} {
		if !InterruptedResult(text) {
			t.Errorf("InterruptedResult(%q) = false, want true", text)
		}
	}
	for _, text := range []string{"", "done", "Rate limit reached", "API Error 500"} {
		if InterruptedResult(text) {
			t.Errorf("InterruptedResult(%q) = true, want false", text)
		}
	}
}

func TestSettled(t *testing.T) {
	issued := time.Unix(1_700_000_000, 0)
	after := issued.Add(time.Second)
	before := issued.Add(-time.Second)
	for _, tc := range []struct {
		name                 string
		busy                 bool
		evidenceAt, issuedAt time.Time
		paneLive             bool
		paneStatus           string
		want                 bool
	}{
		{"busy flag cleared settles", false, time.Time{}, issued, false, "", true},
		// The P1-2 regression: interactive TUI Claude is absent from n.agents (paneLive=false) and p.busy stays
		// true until the translated interrupted result is read; the matching evidence must settle the wait.
		{"tui interrupted result settles while busy and pane unknown", true, after, issued, false, "", true},
		{"older interrupted result from a previous turn does not settle", true, before, issued, false, "", false},
		{"no evidence yet and pane still working", true, time.Time{}, issued, true, proto.StatusWorking, false},
		{"host pane reports interrupted rest", true, time.Time{}, issued, true, proto.StatusInterrupted, true},
		{"host pane idle rest", true, time.Time{}, issued, true, proto.StatusIdle, true},
		{"dead pane with no evidence does not settle", true, time.Time{}, issued, false, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Settled(tc.busy, tc.evidenceAt, tc.issuedAt, tc.paneLive, tc.paneStatus); got != tc.want {
				t.Fatalf("Settled()=%v want %v", got, tc.want)
			}
		})
	}
}

func TestAnswerAgainExecutionTool(t *testing.T) {
	for _, name := range []string{"Bash", "PowerShell", "Write", "Edit", "MultiEdit", "NotebookEdit", "Shell", "Exec", "Command", "Task"} {
		if !AnswerAgainExecutionTool(name) {
			t.Errorf("%s must be blocked in an answer-only turn", name)
		}
	}
	for _, name := range []string{"Read", "Grep", "Glob", "WebFetch", "mcp__persona__x"} {
		if AnswerAgainExecutionTool(name) {
			t.Errorf("%s must remain available for the answer-again recovery", name)
		}
	}
}

func TestAnswerOnlyGuards(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var g AnswerOnlyGuards
	if g.Blocked("s1", "Bash", now) {
		t.Fatal("nil/zero guard must not block")
	}
	g.Arm("s1", now)
	if !g.Blocked("s1", "Bash", now.Add(time.Second)) {
		t.Fatal("armed Bash must be blocked")
	}
	if g.Blocked("s1", "Read", now.Add(time.Second)) {
		t.Fatal("read-only tool must not be blocked")
	}
	if g.Blocked("s2", "Bash", now.Add(time.Second)) {
		t.Fatal("other session must not be blocked")
	}
	if g.Blocked("s1", "Bash", now.Add(AnswerOnlyTTL+time.Second)) {
		t.Fatal("expired guard must not block")
	}
	g.Arm("s1", now)
	g.Disarm("s1")
	if g.Blocked("s1", "Bash", now.Add(time.Second)) {
		t.Fatal("disarmed guard must not block")
	}
}
