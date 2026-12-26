package taskapp

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

func TestReadonlyReuseNeedsExplicitScopeChange(t *testing.T) {
	writable := "acceptEdits"
	for _, tc := range []struct {
		name, why, capability string
		mode                  *string
		approval              bool
	}{
		{name: "omitted readonly and permission", why: "continue the work"},
		{name: "reuse without continuation", mode: &writable},
		{name: "generated continuation reason", why: "continuation", mode: &writable},
		{name: "explicit continuation", why: "implement the diagnosed fix", mode: &writable, approval: true},
		{name: "explicit capability", why: "implement the diagnosed fix", capability: "workspace", approval: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			approval, err := CheckReadonlyReuse("todo_example", tc.why, tc.mode, tc.capability)
			if approval != tc.approval || tc.approval && err != nil || !tc.approval && (err == nil || !strings.Contains(err.Error(), "todo_example")) {
				t.Fatalf("approval = %v, error = %v", approval, err)
			}
		})
	}
}

func TestOwnerReadonlyApproval(t *testing.T) {
	at := time.Now().UTC()
	scoped := db.TodoDecisionRow{Source: db.DecisionCard, CreatedAt: at.Add(time.Minute), ExecutionMode: "default"}
	if _, ok := OwnerReadonlyApproval([]db.TodoDecisionRow{scoped}, at); ok {
		t.Fatal("a scoped permission cannot authorize an unrelated writable assignment")
	}
	for _, tc := range []struct {
		name           string
		source         string
		question       string
		choice, reason string
		at             time.Time
		grants         bool
		want           bool
	}{
		{name: "writable option without explicit grant", source: db.DecisionManual, choice: "Approve and use a writable Agent", at: at.Add(time.Minute)},
		{name: "implementation words without explicit grant", source: db.DecisionThread, choice: "Investigation done", reason: "直接修复并提交", at: at.Add(time.Minute)},
		{name: "card yes without grants_execute", source: db.DecisionCard, question: "Allow a writable implementation Agent?", choice: "Yes", at: at.Add(time.Minute)},
		{name: "explicit execute grant", source: db.DecisionCard, choice: "Execute the implementation", grants: true, at: at.Add(time.Minute), want: true},
		{name: "agent note", source: db.DecisionAgent, choice: "Use writable permissions", at: at.Add(time.Minute)},
		{name: "outcome", source: db.DecisionOutcome, choice: "Approved writable implementation", at: at.Add(time.Minute)},
		{name: "ordinary owner question", source: db.DecisionManual, question: "Which region?", choice: "Production", at: at.Add(time.Minute)},
		{name: "owner keeps readonly", source: db.DecisionManual, choice: "Keep investigating", reason: "Do not edit yet", at: at.Add(time.Minute)},
		{name: "before start", source: db.DecisionManual, choice: "Approve writable implementation", at: at.Add(-time.Second)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			created := tc.at
			if created.IsZero() {
				created = at
			}
			_, got := OwnerReadonlyApproval([]db.TodoDecisionRow{{Source: tc.source, Question: tc.question, Choice: tc.choice,
				Reason: tc.reason, GrantsExecute: tc.grants, CreatedAt: created}}, at)
			if got != tc.want {
				t.Fatalf("approved = %v, want %v", got, tc.want)
			}
		})
	}
	if _, ok := OwnerReadonlyApproval([]db.TodoDecisionRow{{Source: db.DecisionManual, Choice: "Approve writable Agent",
		CreatedAt: at.Add(time.Minute)}}, time.Time{}); ok {
		t.Fatal("legacy read-only start without a timestamp must fail closed")
	}
}

func TestPersistedReadonlyTaskModes(t *testing.T) {
	if !IsReadonlyTask(true, "bypassPermissions", "") || !IsReadonlyTask(false, "plan", "") || !IsReadonlyTask(false, "", "readonly") ||
		IsReadonlyTask(false, "default", "workspace") {
		t.Fatal("persisted read-only task markers were interpreted incorrectly")
	}
}

func TestReadonlyPermissionKeepsExplicitPlan(t *testing.T) {
	plan, defaultMode := "plan", "default"
	if ReadonlyPermission(true, &plan) != "plan" || ReadonlyPermission(true, &defaultMode) != "default" ||
		ReadonlyPermission(true, nil) != "default" || ReadonlyPermission(false, nil) != "plan" {
		t.Fatal("read-only permission did not retain the requested sandbox")
	}
}

func TestAdvanceReadonlyFallbackIgnoresAnswerResume(t *testing.T) {
	start := time.Date(2026, 12, 22, 13, 0, 0, 0, time.UTC)
	approved := start.Add(10 * time.Minute)
	resumed := approved.Add(time.Second)

	var got, resume time.Time
	got, resume = AdvanceReadonlyFallback(got, resume, "role_pipeline", start)
	got, resume = AdvanceReadonlyFallback(got, resume, "answer_resume", resumed)
	got = ResolveReadonlyFallback(got, resume)
	if !got.Equal(start) {
		t.Fatalf("readonly fallback = %v, want %v (answer_resume must not advance readonlyAt)", got, start)
	}
	if _, ok := OwnerReadonlyApproval([]db.TodoDecisionRow{{Source: db.DecisionCard, Choice: "Apply fix", GrantsExecute: true, CreatedAt: approved}}, got); !ok {
		t.Fatal("owner decision after original start must approve writable continuation after answer_resume relink")
	}

	var onlyPrimary, onlyResume time.Time
	onlyPrimary, onlyResume = AdvanceReadonlyFallback(onlyPrimary, onlyResume, "answer_resume", resumed)
	onlyGot := ResolveReadonlyFallback(onlyPrimary, onlyResume)
	if !onlyGot.Equal(resumed) {
		t.Fatalf("resume-only readonly fallback = %v, want %v", onlyGot, resumed)
	}
	if _, ok := OwnerReadonlyApproval([]db.TodoDecisionRow{{Source: db.DecisionCard, Choice: "Stale choice", GrantsExecute: true, CreatedAt: approved}}, onlyGot); ok {
		t.Fatal("decision before answer_resume lower bound must not approve legacy resume-only task")
	}
	if _, ok := OwnerReadonlyApproval([]db.TodoDecisionRow{{Source: db.DecisionCard, Choice: "Post-resume approval", GrantsExecute: true, CreatedAt: resumed.Add(time.Second)}}, onlyGot); !ok {
		t.Fatal("decision after answer_resume lower bound must approve legacy resume-only task")
	}

	sliceFallback := ReadonlyAgentsFallback(2, func(i int) (string, time.Time) {
		if i == 0 {
			return "role_pipeline", start
		}
		return "answer_resume", resumed
	})
	if !sliceFallback.Equal(start) {
		t.Fatalf("ReadonlyAgentsFallback = %v, want %v", sliceFallback, start)
	}
}

func TestRecordAndCheckNoReportChannel(t *testing.T) {
	// Empty / unmarked input is fail-closed.
	type worker struct {
		active, review   bool
		machine, session string
	}
	check := func(noReport []string, ws ...worker) bool {
		return AllWorkersConfirmedNoReportChannel(noReport, len(ws), func(i int) (bool, bool, string, string) {
			w := ws[i]
			return w.active, w.review, w.machine, w.session
		})
	}

	if check(nil, worker{active: true, machine: "box", session: "s1"}) {
		t.Fatal("nil noReportSessions must fail closed")
	}
	if check([]string{"box/s1"}) {
		t.Fatal("zero workers must fail closed")
	}
	if check([]string{"box/s1"}, worker{active: false, machine: "box", session: "s1"}) {
		t.Fatal("inactive workers only must fail closed")
	}
	if check([]string{"box/s1"}, worker{active: true, review: true, machine: "box", session: "s1"}) {
		t.Fatal("review-only sessions must fail closed")
	}
	if check([]string{"box/s1"}, worker{active: true, machine: "", session: "s1"}) ||
		check([]string{"box/s1"}, worker{active: true, machine: "box", session: ""}) {
		t.Fatal("missing machine or session identity must fail closed")
	}

	var list []string
	// Recording empty identity is a no-op.
	if got := RecordNoReportChannel(list, "", "s1", false); len(got) != 0 {
		t.Fatalf("empty machine recorded: %v", got)
	}
	if got := RecordNoReportChannel(list, "box", "", false); len(got) != 0 {
		t.Fatalf("empty session recorded: %v", got)
	}

	// Recording a no-channel worker enables confirmation idempotently without mutating the input slice.
	list = RecordNoReportChannel(list, "box", "s1", false)
	again := RecordNoReportChannel(list, "box", "s1", false)
	if len(again) != 1 || again[0] != "box/s1" {
		t.Fatalf("idempotent no-channel record = %v, want [box/s1]", again)
	}
	if !check(list,
		worker{active: true, machine: "box", session: "s1"},
		worker{active: true, review: true, machine: "box", session: "rev1"},
		worker{active: false, machine: "box", session: "old-channel"},
	) {
		t.Fatal("all active non-review workers confirmed without channel should return true")
	}

	// Adding an unmarked or channel-capable active worker immediately flips back to fail-closed.
	if check(list,
		worker{active: true, machine: "box", session: "s1"},
		worker{active: true, machine: "box", session: "s2"},
	) {
		t.Fatal("unmarked second active worker must fail closed")
	}

	// Confirming a second no-channel worker allows both together.
	list2 := RecordNoReportChannel(list, "box", "s2", false)
	if len(list) != 1 {
		t.Fatalf("RecordNoReportChannel mutated caller slice: %v", list)
	}
	if !check(list2,
		worker{active: true, machine: "box", session: "s1"},
		worker{active: true, machine: "box", session: "s2"},
	) {
		t.Fatal("two confirmed no-channel workers should return true")
	}

	// Recording hasChannel=true removes the session and restores fail-closed enforcement.
	cleared := RecordNoReportChannel(list2, "box", "s1", true)
	if len(cleared) != 1 || cleared[0] != "box/s2" {
		t.Fatalf("removing s1 = %v, want [box/s2]", cleared)
	}
	if check(cleared, worker{active: true, machine: "box", session: "s1"}) {
		t.Fatal("removed session must fail closed")
	}
	if empty := RecordNoReportChannel(cleared, "box", "s2", true); empty != nil {
		t.Fatalf("removing last session = %v, want nil", empty)
	}
}
