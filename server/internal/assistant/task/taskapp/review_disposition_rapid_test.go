package taskapp_test

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"pgregory.net/rapid"
)

func TestNormalizeOptionalFollowUpRapid(t *testing.T) {
	verdicts := []string{"accepted", "rework", "needs_user", "parked", "cancelled", "stage"}
	modes := []string{"", "done", "fix_now", "decide", "scheduled", "dropped", "  DECIDE ", "later", "unknown_mode"}

	rapid.Check(t, func(rt *rapid.T) {
		verdict := rapid.SampledFrom(verdicts).Draw(rt, "verdict")
		rawScope := rapid.StringN(0, 700, 700).Draw(rt, "scope")
		rawID := rapid.SampledFrom([]string{"", " ", "todo_parent", " todo_child ", "todo_missing"}).Draw(rt, "followUpID")
		rawMode := rapid.SampledFrom(modes).Draw(rt, "mode")

		scope, id, mode, advisory := taskapp.NormalizeOptionalFollowUp(verdict, rawScope, rawID, rawMode)

		if !taskapp.ValidFollowUpMode(mode) {
			rt.Fatalf("persisted invalid follow_up_mode %q from raw %q", mode, rawMode)
		}
		if strings.ContainsAny(scope, "\r\n") {
			rt.Fatalf("normalized scope contains newline: %q", scope)
		}
		if utf8.RuneCountInString(scope) > 600 {
			rt.Fatalf("normalized scope exceeds 600 runes: %d", utf8.RuneCountInString(scope))
		}
		if verdict != "accepted" {
			if scope != "" || id != "" || mode != "" {
				rt.Fatalf("non-accepted verdict %q kept follow-up fields: (%q, %q, %q)", verdict, scope, id, mode)
			}
			hadInput := strings.TrimSpace(rawScope) != "" || strings.TrimSpace(rawID) != "" || strings.TrimSpace(rawMode) != ""
			if hadInput && advisory == "" {
				rt.Fatalf("non-accepted verdict %q silently dropped non-empty follow-up input without note", verdict)
			}
			if !hadInput && advisory != "" {
				rt.Fatalf("non-accepted verdict %q emitted note for empty input: %q", verdict, advisory)
			}
			return
		}
		if id != strings.TrimSpace(rawID) {
			rt.Fatalf("accepted id = %q, want trimmed %q", id, strings.TrimSpace(rawID))
		}
		normMode := taskapp.NormalizeFollowUpMode(rawMode)
		if taskapp.ValidFollowUpMode(normMode) {
			if mode != normMode {
				rt.Fatalf("valid mode %q was changed to %q", normMode, mode)
			}
		} else {
			if mode != "" {
				rt.Fatalf("invalid mode %q was not cleared: %q", rawMode, mode)
			}
			if !strings.Contains(advisory, "unrecognized follow_up_mode") {
				rt.Fatalf("invalid mode %q produced no advisory: %q", rawMode, advisory)
			}
		}
	})
}

func TestFollowUpLinkAdvisoryRapid(t *testing.T) {
	modes := []string{
		"",
		taskapp.FollowUpModeDone,
		taskapp.FollowUpModeFixNow,
		taskapp.FollowUpModeDecide,
		taskapp.FollowUpModeScheduled,
		taskapp.FollowUpModeDropped,
	}
	ids := []string{"", "todo_self", "todo_parent", "todo_other"}

	rapid.Check(t, func(rt *rapid.T) {
		mode := rapid.SampledFrom(modes).Draw(rt, "mode")
		followUpID := rapid.SampledFrom(ids).Draw(rt, "followUpID")
		found := rapid.Bool().Draw(rt, "found")
		linked := rapid.Bool().Draw(rt, "linked")
		isParent := rapid.Bool().Draw(rt, "isParent")
		closed := rapid.Bool().Draw(rt, "closed")
		cancelled := closed && rapid.Bool().Draw(rt, "cancelled")
		failedStart := closed && !cancelled && rapid.Bool().Draw(rt, "failedStart")
		openDec := rapid.Bool().Draw(rt, "openDec")
		ansDec := rapid.Bool().Draw(rt, "ansDec")
		activeAgent := rapid.Bool().Draw(rt, "activeAgent")
		hasPlan := rapid.Bool().Draw(rt, "hasPlan")
		activeSup := rapid.Bool().Draw(rt, "activeSup")
		scheduleTime := rapid.Bool().Draw(rt, "scheduleTime")
		parkWait := rapid.Bool().Draw(rt, "parkWait")

		got := taskapp.FollowUpLinkAdvisory(
			mode, "todo_self", followUpID,
			found, linked, isParent, closed, cancelled, failedStart,
			openDec, ansDec, activeAgent, hasPlan, activeSup, scheduleTime, parkWait,
		)
		if followUpID == "" {
			if got != "" {
				rt.Fatalf("empty followUpID returned note %q", got)
			}
			return
		}
		if followUpID == "todo_self" {
			if !strings.Contains(got, "points to this task itself") {
				rt.Fatalf("self link missed note: %q", got)
			}
			return
		}
		if !found {
			if !strings.Contains(got, "was not found") {
				rt.Fatalf("missing todo missed note: %q", got)
			}
			return
		}
		if !linked && !isParent {
			if !strings.Contains(got, "not linked") {
				rt.Fatalf("unlinked todo missed note: %q", got)
			}
			return
		}
		if isParent && !closed && mode == "" && got != "" {
			rt.Fatalf("open parent follow-up produced unexpected note: %q", got)
		}
	})
}

func TestParentCloseoutStateTransitionsRapid(t *testing.T) {
	type childState struct {
		id          string
		open        bool
		cancelled   bool
		startFailed bool
		reopenedAt  *time.Time
	}

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 5).Draw(rt, "children")
		children := make([]childState, n)
		for i := range n {
			children[i] = childState{id: fmt.Sprintf("child_%d", i+1), open: true}
		}
		parentOpen := true
		parentHasAgent := false
		var parentReopened *time.Time
		now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)

		checkInvariants := func() {
			allTerminal := true
			for _, c := range children {
				if c.open {
					allTerminal = false
					break
				}
			}
			gotReady := taskapp.ParentCloseoutReady(parentOpen && !parentHasAgent, len(children), func(i int) bool {
				return children[i].open
			})
			wantReady := parentOpen && !parentHasAgent && allTerminal
			if gotReady != wantReady {
				rt.Fatalf("ParentCloseoutReady = %v, want %v (parentOpen=%v agent=%v children=%+v)",
					gotReady, wantReady, parentOpen, parentHasAgent, children)
			}
		}

		steps := rapid.IntRange(1, 15).Draw(rt, "steps")
		for step := range steps {
			now = now.Add(time.Minute)
			action := rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("action_%d", step))
			idx := rapid.IntRange(0, n-1).Draw(rt, fmt.Sprintf("child_%d", step))
			switch action {
			case 0: // accept child independently of parent state
				children[idx].open = false
				children[idx].cancelled = false
				children[idx].startFailed = false
			case 1: // cancel child
				children[idx].open = false
				children[idx].cancelled = true
				children[idx].startFailed = false
			case 2: // child start failed
				children[idx].open = false
				children[idx].cancelled = false
				children[idx].startFailed = true
			case 3: // reopen child
				ts := now
				children[idx].open = true
				children[idx].cancelled = false
				children[idx].startFailed = false
				children[idx].reopenedAt = &ts
			case 4: // toggle parent active agent
				parentHasAgent = !parentHasAgent
			case 5: // close or reopen parent
				if parentOpen {
					parentOpen = false
				} else {
					ts := now
					parentOpen = true
					parentReopened = &ts
				}
			}
			checkInvariants()
			key1 := taskapp.ParentCloseoutKey(parentReopened, len(children), func(i int) (string, bool, bool, *time.Time) {
				c := children[i]
				return c.id, c.cancelled, c.startFailed, c.reopenedAt
			})
			if key1 == "" {
				rt.Fatal("ParentCloseoutKey returned empty key")
			}
		}
	})
}
