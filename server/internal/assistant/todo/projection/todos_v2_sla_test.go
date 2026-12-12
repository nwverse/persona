package projection

import (
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestProjectionPendingReviewSLAGatedByTodosV2(t *testing.T) {
	since := testNow
	base := Facts{
		ID:        "todo_pr_sla",
		Title:     "Wait for supervisor review",
		CreatedAt: since.Add(-time.Hour),
		UpdatedAt: since,
		Origin:    "conv_main",
		Agents:    []Agent{{MachineID: "m1", SessionID: "s1", Title: "Worker"}},
		Sessions:  []proto.Session{{MachineID: "m1", SessionID: "s1", State: proto.StateIdle, StateSince: since, UpdatedAt: since}},
		Supervision: &Supervision{
			Supervisor:   "conv_lead",
			State:        reviewPending,
			PendingSince: at(since),
			UpdatedAt:    since,
		},
	}

	// todos_v2 == false: legacy behavior is preserved at <2h, 2h..24h, and >24h.
	legacy1h := View(base, since.Add(time.Hour))
	legacy12h := View(base, since.Add(12*time.Hour))
	legacy25h := View(base, since.Add(25*time.Hour))
	for name, v := range map[string]assistantwire.TodoSummary{"1h": legacy1h, "12h": legacy12h, "25h": legacy25h} {
		if v.Phase != assistantwire.TodoPhaseReady || v.Section != assistantwire.TodoListSectionJustFinished || v.Reason != assistantwire.TodoReasonFinishedUnseen {
			t.Fatalf("legacy %s: got phase=%q section=%q reason=%q, want ready/just_finished/finished_unseen", name, v.Phase, v.Section, v.Reason)
		}
		if !v.NextChangeAt.IsZero() {
			t.Fatalf("legacy %s: unexpected next_change_at=%v", name, v.NextChangeAt)
		}
	}

	// todos_v2 == true: stays in working for <= 24h (with next_change_at at +24h), then escalates to needs_you.
	v2 := base
	v2.TodosV2 = true
	wantEscalateAt := since.Add(24 * time.Hour).UTC()

	running := v2
	running.Sessions = []proto.Session{{MachineID: "m1", SessionID: "s1", State: proto.StateWorking, UpdatedAt: since}}
	VisitRows([]Facts{v2, running}, since.Add(time.Hour), func(i int, v assistantwire.TodoSummary, _ *assistantwire.TodoWait, board string, _ assistantwire.TodoBlockerID) {
		if got, want := board, []string{string(assistantwire.TodoBoardSectionKeyPendingReview), ""}[i]; got != want || v.Section != assistantwire.TodoListSectionWorking {
			t.Errorf("row %d: board=%q (want %q), compatibility section=%q (want working)", i, got, want, v.Section)
		}
	})

	for _, tc := range []struct {
		name string
		at   time.Time
	}{
		{"<2h", since.Add(time.Hour)},
		{"2h..24h", since.Add(12 * time.Hour)},
		{"just_before_24h", since.Add(24*time.Hour - time.Second)},
	} {
		v := View(v2, tc.at)
		if v.Phase != assistantwire.TodoPhaseWorking || v.Section != assistantwire.TodoListSectionWorking || v.Reason != assistantwire.TodoReasonPersonaWorking {
			t.Fatalf("todos_v2 %s: got phase=%q section=%q reason=%q, want working/working/persona_working", tc.name, v.Phase, v.Section, v.Reason)
		}
		if !v.NextChangeAt.Equal(wantEscalateAt) {
			t.Fatalf("todos_v2 %s: next_change_at=%v, want %v", tc.name, v.NextChangeAt, wantEscalateAt)
		}
		counts := Counts([]Facts{v2}, []assistantwire.TodoSummary{v})
		if counts.NeedsYou != 0 || counts.InProgress != 1 {
			t.Fatalf("todos_v2 %s: counts=%+v, want needs_you=0 in_progress=1", tc.name, counts)
		}
	}

	for _, tc := range []struct {
		name string
		at   time.Time
	}{
		{"at_24h", since.Add(24 * time.Hour)},
		{"after_24h", since.Add(25 * time.Hour)},
	} {
		v := View(v2, tc.at)
		if v.Phase != assistantwire.TodoPhaseNeedsYou || v.Section != assistantwire.TodoListSectionNeedsYou || v.Reason != assistantwire.TodoReasonOwnerDecides {
			t.Fatalf("todos_v2 %s: got phase=%q section=%q reason=%q, want needs_you/needs_you/owner_decides", tc.name, v.Phase, v.Section, v.Reason)
		}
		counts := Counts([]Facts{v2}, []assistantwire.TodoSummary{v})
		if counts.NeedsYou != 1 || counts.InProgress != 0 {
			t.Fatalf("todos_v2 %s: counts=%+v, want needs_you=1 in_progress=0", tc.name, counts)
		}
	}

	// Turning todos_v2 back off restores the exact legacy view without data loss.
	v2.TodosV2 = false
	if got := View(v2, since.Add(25*time.Hour)); !reflect.DeepEqual(got, legacy25h) {
		t.Fatalf("rollback mismatch:\ngot:  %+v\nwant: %+v", got, legacy25h)
	}
}

func TestProjectionCanWaitAgingGatedByTodosV2(t *testing.T) {
	askedAt := testNow
	base := Facts{
		ID:        "todo_can_wait_sla",
		Title:     "Pick rollout window",
		CreatedAt: askedAt.Add(-time.Hour),
		UpdatedAt: askedAt,
		Origin:    "conv_main",
		Ask: &Ask{
			Outcome:     outcomeDecide,
			Verdict:     reviewNeedsUser,
			AskedAt:     askedAt,
			Question:    "Ship today or tomorrow?",
			Recommend:   "Tomorrow",
			ForBriefing: true,
			Options: []assistantwire.OwnerAskOption{
				{Label: "Today", LeadsTo: "Faster"},
				{Label: "Tomorrow", LeadsTo: "Safer"},
			},
		},
	}

	// todos_v2 == false: stays visible with can_wait urgency even past 48h, with no aging next_change_at.
	legacy72h := View(base, askedAt.Add(72*time.Hour))
	if legacy72h.Section != assistantwire.TodoListSectionNeedsYou || !legacy72h.CanWait || !legacy72h.NextChangeAt.IsZero() {
		t.Fatalf("legacy 72h: got section=%q can_wait=%t next_change_at=%v", legacy72h.Section, legacy72h.CanWait, legacy72h.NextChangeAt)
	}
	if counts := Counts([]Facts{base}, []assistantwire.TodoSummary{legacy72h}); counts.NeedsYou != 1 {
		t.Fatalf("legacy 72h: needs_you=%d, want 1", counts.NeedsYou)
	}

	// todos_v2 == true: stays visible with can_wait urgency <48h with next_change_at at +48h, then ages into active needs_you.
	v2 := base
	v2.TodosV2 = true
	wantAgeAt := askedAt.Add(48 * time.Hour).UTC()

	for _, tc := range []struct {
		name string
		at   time.Time
	}{
		{"12h", askedAt.Add(12 * time.Hour)},
		{"just_before_48h", askedAt.Add(48*time.Hour - time.Second)},
	} {
		v := View(v2, tc.at)
		if v.Phase != assistantwire.TodoPhaseNeedsYou || v.Section != assistantwire.TodoListSectionNeedsYou || !v.CanWait {
			t.Fatalf("todos_v2 %s: got phase=%q section=%q can_wait=%t, want needs_you/needs_you/true", tc.name, v.Phase, v.Section, v.CanWait)
		}
		if len(v.Asks) != 1 || !v.Asks[0].CanWait {
			t.Fatalf("todos_v2 %s: asks=%+v, want single can_wait ask", tc.name, v.Asks)
		}
		if !v.NextChangeAt.Equal(wantAgeAt) {
			t.Fatalf("todos_v2 %s: next_change_at=%v, want %v", tc.name, v.NextChangeAt, wantAgeAt)
		}
		if counts := Counts([]Facts{v2}, []assistantwire.TodoSummary{v}); counts.NeedsYou != 1 {
			t.Fatalf("todos_v2 %s: needs_you=%d, want 1", tc.name, counts.NeedsYou)
		}
	}

	for _, tc := range []struct {
		name string
		at   time.Time
	}{
		{"at_48h", askedAt.Add(48 * time.Hour)},
		{"after_48h", askedAt.Add(49 * time.Hour)},
	} {
		v := View(v2, tc.at)
		if v.Phase != assistantwire.TodoPhaseNeedsYou || v.Section != assistantwire.TodoListSectionNeedsYou || v.Reason != assistantwire.TodoReasonOwnerDecides || v.CanWait {
			t.Fatalf("todos_v2 %s: got phase=%q section=%q reason=%q can_wait=%t, want needs_you/needs_you/owner_decides/false", tc.name, v.Phase, v.Section, v.Reason, v.CanWait)
		}
		if len(v.Asks) != 1 || v.Asks[0].CanWait {
			t.Fatalf("todos_v2 %s: asks=%+v, want single active ask with can_wait=false", tc.name, v.Asks)
		}
		if counts := Counts([]Facts{v2}, []assistantwire.TodoSummary{v}); counts.NeedsYou != 1 {
			t.Fatalf("todos_v2 %s: needs_you=%d, want 1", tc.name, counts.NeedsYou)
		}
	}

	// Rollback restores legacy can_wait identically.
	v2.TodosV2 = false
	if got := View(v2, askedAt.Add(72*time.Hour)); !reflect.DeepEqual(got, legacy72h) {
		t.Fatalf("rollback mismatch:\ngot:  %+v\nwant: %+v", got, legacy72h)
	}
}

func TestTodoProjectionTimeBoundariesGolden(t *testing.T) {
	zone := time.FixedZone("owner", 8*60*60)
	day := time.Date(2026, 11, 11, 0, 0, 0, 0, zone)
	since := day.Add(-2 * time.Hour)
	facts := Facts{TodosV2: true, ID: "todo_review", CreatedAt: since, UpdatedAt: since, DueDate: "2026-11-11", Loc: zone,
		PendingReviewSLAHours: 12, Supervision: &Supervision{State: reviewPending, PendingSince: &since, UpdatedAt: since}}
	escalation := since.Add(12 * time.Hour)
	if got := NextReadBoundary(&facts, since); !got.Equal(day) {
		t.Fatalf("first board wake = %v, want local midnight %v", got, day)
	}
	if got := NextReadBoundary(&facts, day); !got.Equal(escalation) {
		t.Fatalf("review wake = %v, want %v", got, escalation)
	}
	if before := View(facts, escalation.Add(-time.Nanosecond)); before.Reason != assistantwire.TodoReasonPersonaWorking || !before.NextChangeAt.Equal(escalation) {
		t.Fatalf("before review escalation: %+v", before)
	}
	if at := View(facts, escalation); at.Reason != assistantwire.TodoReasonOwnerDecides || at.Section != assistantwire.TodoListSectionNeedsYou {
		t.Fatalf("at review escalation: %+v", at)
	}
	if got := NextReadBoundary(&facts, escalation); !got.Equal(day.AddDate(0, 0, 1)) {
		t.Fatalf("next wake after escalation = %v, want end of due day", got)
	}
}

func TestTodoProjectionStepSLAGolden(t *testing.T) {
	since := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	deadline := since.Add(12 * time.Hour)
	parent := Facts{TodosV2: true, ID: "todo_parent", CreatedAt: since, UpdatedAt: since, PendingReviewSLAHours: 12, Steps: []Facts{{
		ID: "todo_step", CreatedAt: since, UpdatedAt: since, PendingReviewSLADisabled: true,
		Supervision: &Supervision{State: reviewPending, PendingSince: &since},
	}}}
	for _, canonical := range []*assistantwire.TodoDisplayState{nil, {Section: "todo", Lifecycle: "open", ExecutionState: "idle"}} {
		parent.Canonical = canonical
		if before := View(parent, deadline.Add(-time.Nanosecond)); before.Section != assistantwire.TodoListSectionWorking {
			t.Fatalf("step did not inherit the parent's quiet window: %+v", before)
		}
		if wake := NextReadBoundary(&parent, since); !wake.Equal(deadline) {
			t.Fatalf("step wake = %v, want %v", wake, deadline)
		}
		want := assistantwire.TodoListSectionNeedsYou
		if canonical != nil {
			want = assistantwire.TodoListSectionTodo
		}
		if at := View(parent, deadline); at.Section != want {
			t.Fatalf("parent with state %+v at step deadline: %+v, want %s", canonical, at, want)
		}
		if !parent.Steps[0].PendingReviewSLADisabled || parent.Steps[0].PendingReviewSLAHours != 0 {
			t.Fatal("rollup mutated the step's own SLA")
		}
	}
}

func TestProjectionPendingReviewSLAPreferences(t *testing.T) {
	base := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	makeFacts := func(todosV2 bool, hours int, disabled bool) Facts {
		since := base
		return Facts{
			ID:                       "todo_pr_sla",
			Title:                    "Pending review task",
			CreatedAt:                base.Add(-time.Hour),
			UpdatedAt:                base,
			TodosV2:                  todosV2,
			PendingReviewSLAHours:    hours,
			PendingReviewSLADisabled: disabled,
			Supervision: &Supervision{
				State:        reviewPending,
				Supervisor:   "conv_sup",
				PendingSince: &since,
				UpdatedAt:    base,
			},
		}
	}

	// todos_v2=false: completely ignores SLA fields (legacy just_finished).
	legacy := View(makeFacts(false, 0, true), base.Add(time.Minute))
	if legacy.Section != assistantwire.TodoListSectionJustFinished {
		t.Fatalf("todos_v2=false section = %q, want %q", legacy.Section, assistantwire.TodoListSectionJustFinished)
	}

	// todos_v2=true, SLA=0 (disabled): surfaces immediately to needs_you.
	imm := View(makeFacts(true, 0, true), base.Add(time.Second))
	if imm.Section != assistantwire.TodoListSectionNeedsYou || imm.Reason != assistantwire.TodoReasonOwnerDecides {
		t.Fatalf("SLA=0 view = %+v, want needs_you/owner_decides", imm)
	}

	// todos_v2=true, SLA=12/24/48h: quiet in working before deadline, escalates to needs_you at deadline.
	for _, hours := range []int{12, 24, 48} {
		f := makeFacts(true, hours, false)
		before := View(f, base.Add(time.Duration(hours)*time.Hour-time.Minute))
		if before.Section != assistantwire.TodoListSectionWorking || before.Reason != assistantwire.TodoReasonPersonaWorking {
			t.Fatalf("SLA=%dh before deadline: got %+v, want working/persona_working", hours, before)
		}
		wantChange := base.Add(time.Duration(hours) * time.Hour)
		if !before.NextChangeAt.Equal(wantChange) {
			t.Fatalf("SLA=%dh next_change_at = %v, want %v", hours, before.NextChangeAt, wantChange)
		}
		at := View(f, wantChange)
		if at.Section != assistantwire.TodoListSectionNeedsYou || at.Reason != assistantwire.TodoReasonOwnerDecides {
			t.Fatalf("SLA=%dh at deadline: got %+v, want needs_you/owner_decides", hours, at)
		}
	}
}

func TestProjectionCanWaitSLAPreferences(t *testing.T) {
	base := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	makeFacts := func(todosV2 bool, hours int, disabled bool) Facts {
		return Facts{
			ID:                 "todo_cw_sla",
			Title:              "Can-wait decision task",
			CreatedAt:          base.Add(-time.Hour),
			UpdatedAt:          base,
			TodosV2:            todosV2,
			CanWaitSLAHours:    hours,
			CanWaitSLADisabled: disabled,
			Ask: &Ask{
				Outcome:     outcomeDecide,
				Verdict:     "decide",
				Question:    "Pick color?",
				AskedAt:     base,
				ForBriefing: true,
			},
		}
	}

	// todos_v2=false: never escalates even after 200h.
	legacy := View(makeFacts(false, 24, false), base.Add(200*time.Hour))
	if legacy.Section != assistantwire.TodoListSectionNeedsYou || !legacy.CanWait {
		t.Fatalf("todos_v2=false can_wait = %+v, want needs_you with deferred urgency", legacy)
	}

	// todos_v2=true, SLA=0 (disabled): never auto-escalates even after 200h.
	never := View(makeFacts(true, 0, true), base.Add(200*time.Hour))
	if never.Section != assistantwire.TodoListSectionNeedsYou || !never.CanWait {
		t.Fatalf("SLA=0 can_wait = %+v, want needs_you with deferred urgency", never)
	}
	if !never.NextChangeAt.IsZero() {
		t.Fatalf("SLA=0 can_wait next_change_at = %v, want zero", never.NextChangeAt)
	}

	// todos_v2=true, SLA=24/48/72h: stays visible and loses deferred urgency at the deadline.
	for _, hours := range []int{24, 48, 72} {
		f := makeFacts(true, hours, false)
		before := View(f, base.Add(time.Duration(hours)*time.Hour-time.Minute))
		if before.Section != assistantwire.TodoListSectionNeedsYou || !before.CanWait {
			t.Fatalf("SLA=%dh before deadline: got %+v, want needs_you with deferred urgency", hours, before)
		}
		wantChange := base.Add(time.Duration(hours) * time.Hour)
		if !before.NextChangeAt.Equal(wantChange) {
			t.Fatalf("SLA=%dh next_change_at = %v, want %v", hours, before.NextChangeAt, wantChange)
		}
		at := View(f, wantChange)
		if at.Section != assistantwire.TodoListSectionNeedsYou || at.CanWait {
			t.Fatalf("SLA=%dh at deadline: got %+v, want needs_you (CanWait=false)", hours, at)
		}
	}
}
