package taskapp_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestNormalizeOptionalFollowUp(t *testing.T) {
	tests := []struct {
		name         string
		verdict      string
		scope        string
		followUp     string
		mode         string
		wantScope    string
		wantFollowUp string
		wantMode     string
		wantAdvisory string
	}{
		{
			name:         "deferred_scope_alone_allowed_with_note",
			verdict:      "accepted",
			scope:        "Track later",
			wantScope:    "Track later",
			wantAdvisory: "without a linked follow_up_todo_id",
		},
		{
			name:         "follow_up_id_alone_allowed_without_deferred_scope",
			verdict:      "accepted",
			followUp:     " todo_child ",
			wantFollowUp: "todo_child",
		},
		{
			name:         "mode_alone_allowed_with_note",
			verdict:      "accepted",
			mode:         " Scheduled ",
			wantMode:     taskapp.FollowUpModeScheduled,
			wantAdvisory: `follow_up_mode "scheduled" was recorded without a linked follow_up_todo_id`,
		},
		{
			name:      "done_mode_without_follow_up_needs_no_note",
			verdict:   "accepted",
			scope:     "Verify fix",
			mode:      taskapp.FollowUpModeDone,
			wantScope: "Verify fix",
			wantMode:  taskapp.FollowUpModeDone,
		},
		{
			name:      "dropped_mode_without_follow_up_needs_no_note",
			verdict:   "accepted",
			scope:     "Optional cleanup",
			mode:      taskapp.FollowUpModeDropped,
			wantScope: "Optional cleanup",
			wantMode:  taskapp.FollowUpModeDropped,
		},
		{
			name:         "unknown_mode_cleared_and_noted",
			verdict:      "accepted",
			scope:        "Fix display bug",
			followUp:     "todo_child",
			mode:         "later",
			wantScope:    "Fix display bug",
			wantFollowUp: "todo_child",
			wantMode:     "",
			wantAdvisory: `unrecognized follow_up_mode "later" was ignored`,
		},
		{
			name:         "non_accepted_clears_follow_up_fields_and_notes",
			verdict:      "parked",
			scope:        "Fix display bug",
			followUp:     "todo_child",
			mode:         taskapp.FollowUpModeDecide,
			wantAdvisory: "apply to accepted reviews only and were ignored",
		},
		{
			name:         "complete_decide_combination_has_no_note",
			verdict:      "accepted",
			scope:        "Decide whether to fix Web model label",
			followUp:     "todo_child",
			mode:         taskapp.FollowUpModeDecide,
			wantScope:    "Decide whether to fix Web model label",
			wantFollowUp: "todo_child",
			wantMode:     taskapp.FollowUpModeDecide,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			scope, id, mode, advisory := taskapp.NormalizeOptionalFollowUp(tc.verdict, tc.scope, tc.followUp, tc.mode)
			if scope != tc.wantScope || id != tc.wantFollowUp || mode != tc.wantMode {
				t.Fatalf("got (%q, %q, %q), want (%q, %q, %q)", scope, id, mode, tc.wantScope, tc.wantFollowUp, tc.wantMode)
			}
			if tc.wantAdvisory == "" {
				if advisory != "" {
					t.Fatalf("unexpected advisory: %q", advisory)
				}
				return
			}
			if !strings.Contains(advisory, tc.wantAdvisory) {
				t.Fatalf("advisory = %q, want substring %q", advisory, tc.wantAdvisory)
			}
		})
	}
}

func TestFollowUpLinkAdvisory(t *testing.T) {
	type state struct {
		found, linked, isParent, closed, cancelled, failedStart bool
		openDecision, answeredDecision                          bool
		activeAgent, hasPlan, activeSup                         bool
		scheduleTime, activeParkWait                            bool
	}
	bareOpen := state{found: true, linked: true}

	tests := []struct {
		name       string
		followUpID string
		mode       string
		s          state
		wantNote   string
	}{
		{
			name:       "empty_follow_up_id_has_no_note",
			followUpID: "",
			s:          bareOpen,
		},
		{
			name:       "self_reference_notes",
			followUpID: "todo_parent",
			s:          bareOpen,
			wantNote:   "points to this task itself",
		},
		{
			name:       "missing_todo_notes",
			followUpID: "todo_missing",
			s:          state{found: false},
			wantNote:   "was not found",
		},
		{
			name:       "parent_link_accepted_without_unlinked_note",
			followUpID: "todo_root",
			s:          state{found: true, isParent: true},
		},
		{
			name:       "unlinked_todo_notes",
			followUpID: "todo_other",
			mode:       taskapp.FollowUpModeDecide,
			s:          state{found: true, linked: false, openDecision: true},
			wantNote:   "not linked",
		},
		{
			name:       "legacy_open_linked_has_no_note",
			followUpID: "todo_child",
			s:          bareOpen,
		},
		{
			name:       "legacy_closed_notes",
			followUpID: "todo_child",
			s:          state{found: true, linked: true, closed: true},
			wantNote:   "already closed",
		},
		{
			name:       "decide_without_decision_notes",
			followUpID: "todo_child",
			mode:       taskapp.FollowUpModeDecide,
			s:          bareOpen,
			wantNote:   "no needs_user decision, so follow_up_mode decide was not recorded",
		},
		{
			name:       "decide_with_open_decision_clean",
			followUpID: "todo_child",
			mode:       taskapp.FollowUpModeDecide,
			s:          state{found: true, linked: true, openDecision: true},
		},
		{
			name:       "fix_now_without_work_notes",
			followUpID: "todo_child",
			mode:       taskapp.FollowUpModeFixNow,
			s:          bareOpen,
			wantNote:   "no active Agent, plan, or supervision yet",
		},
		{
			name:       "fix_now_with_active_agent_clean",
			followUpID: "todo_child",
			mode:       taskapp.FollowUpModeFixNow,
			s:          state{found: true, linked: true, activeAgent: true},
		},
		{
			name:       "scheduled_without_time_notes",
			followUpID: "todo_child",
			mode:       taskapp.FollowUpModeScheduled,
			s:          bareOpen,
			wantNote:   "no reminder/due time or active wait yet",
		},
		{
			name:       "scheduled_with_due_time_clean",
			followUpID: "todo_child",
			mode:       taskapp.FollowUpModeScheduled,
			s:          state{found: true, linked: true, scheduleTime: true},
		},
		{
			name:       "done_on_open_todo_notes",
			followUpID: "todo_child",
			mode:       taskapp.FollowUpModeDone,
			s:          bareOpen,
			wantNote:   "not completed yet",
		},
		{
			name:       "done_on_completed_todo_clean",
			followUpID: "todo_child",
			mode:       taskapp.FollowUpModeDone,
			s:          state{found: true, linked: true, closed: true},
		},
		{
			name:       "dropped_on_open_todo_notes",
			followUpID: "todo_child",
			mode:       taskapp.FollowUpModeDropped,
			s:          bareOpen,
			wantNote:   "still open",
		},
		{
			name:       "dropped_on_cancelled_todo_clean",
			followUpID: "todo_child",
			mode:       taskapp.FollowUpModeDropped,
			s:          state{found: true, linked: true, closed: true, cancelled: true},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := taskapp.FollowUpLinkAdvisory(
				tc.mode, "todo_parent", tc.followUpID,
				tc.s.found, tc.s.linked, tc.s.isParent, tc.s.closed, tc.s.cancelled, tc.s.failedStart,
				tc.s.openDecision, tc.s.answeredDecision,
				tc.s.activeAgent, tc.s.hasPlan, tc.s.activeSup,
				tc.s.scheduleTime, tc.s.activeParkWait,
			)
			if tc.wantNote == "" {
				if got != "" {
					t.Fatalf("unexpected note: %q", got)
				}
				return
			}
			if !strings.Contains(got, tc.wantNote) {
				t.Fatalf("got = %q, want substring %q", got, tc.wantNote)
			}
		})
	}
}

func TestFollowUpDecisionPieceAllowed(t *testing.T) {
	if !taskapp.FollowUpDecisionPieceAllowed(true, false, true, true, false, false, true) {
		t.Fatal("open supervised parent with authorized supervisor should allow child decision piece")
	}
	if taskapp.FollowUpDecisionPieceAllowed(true, false, true, false, false, false, true) {
		t.Fatal("unauthorized cross-conversation reviewer must not open a child decision piece")
	}
	if taskapp.FollowUpDecisionPieceAllowed(true, true, true, true, false, false, true) {
		t.Fatal("closed parent must not mint an unsupervised child decision piece")
	}
	if taskapp.FollowUpDecisionPieceAllowed(true, false, true, true, false, true, true) {
		t.Fatal("already-supervised child uses its own ledger, not decision piece")
	}
}

func TestMovedReviewHelpers(t *testing.T) {
	if got := taskapp.NormalizeFollowUpMode("  DeCiDe "); got != taskapp.FollowUpModeDecide {
		t.Fatalf("NormalizeFollowUpMode = %q", got)
	}
	if !taskapp.FollowUpAllowsNoTodo(taskapp.FollowUpModeDone) || !taskapp.FollowUpAllowsNoTodo(taskapp.FollowUpModeDropped) {
		t.Fatal("done and dropped should allow no follow-up to-do")
	}
	if taskapp.FollowUpAllowsNoTodo(taskapp.FollowUpModeDecide) || taskapp.FollowUpAllowsNoTodo("") {
		t.Fatal("decide and empty mode should not allow omitting follow-up to-do")
	}
	checks := []assistantwire.ReviewCheck{{Criterion: "C1", Met: false, Evidence: "missing"}}
	if got := taskapp.ReviewSupersededReason("rework", "", "", "", checks); got != "C1: missing" {
		t.Fatalf("ReviewSupersededReason = %q", got)
	}
	if got := taskapp.ReviewReply("note", checks); !strings.Contains(got, "C1: missing") {
		t.Fatalf("ReviewReply = %q", got)
	}
	if got := taskapp.LinkedParentIDs("p1", []string{"p2"}); len(got) != 2 || got[0] != "p2" || got[1] != "p1" {
		t.Fatalf("LinkedParentIDs = %#v", got)
	}
	if !taskapp.IsActiveSupervisionState("working") || taskapp.IsActiveSupervisionState("needs_user") {
		t.Fatal("IsActiveSupervisionState mismatch")
	}
	if !taskapp.HasScheduleTime(nil, nil, "2026-12-20", nil) || taskapp.HasScheduleTime(nil, nil, "", nil) {
		t.Fatal("HasScheduleTime mismatch")
	}
}

// The findings verdict went with the investigation gate. A caller with an older tool schema must not store it as a state.
func TestRetiredFindingsVerdictIsRefused(t *testing.T) {
	for name, err := range map[string]error{
		"supervisor": taskapp.ValidateVerdict("findings", "", "", "", false, false, false),
		"leader":     taskapp.ValidateLeaderVerdict("findings", "", "", false, false),
	} {
		if err == nil || !strings.Contains(err.Error(), "verdict must be accepted") || strings.Contains(err.Error(), "findings") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
