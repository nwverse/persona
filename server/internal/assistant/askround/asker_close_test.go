package askround

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestIrreversible(t *testing.T) {
	past := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		deadline time.Time
		revers   bool
		source   string
		want     bool
	}{
		{"no deadline, no source", time.Time{}, false, "", false},
		{"a reversible deadline", past, true, "", false},
		{"an irreversible deadline", past, false, "", true},
		{"a zero deadline with the irreversible card source", time.Time{}, false, "decision_irreversible", true},
		{"a zero deadline with the money source", time.Time{}, false, "plan_money", true},
		{"a zero deadline with the outward source", time.Time{}, false, "decision_outward", true},
		{"another source", time.Time{}, false, "notify_scheduled", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Irreversible(tc.deadline, tc.revers, tc.source); got != tc.want {
				t.Fatalf("Irreversible = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestAskerToJudge(t *testing.T) {
	if got := AskerToJudge("s1", time.Time{}); got != "s1" {
		t.Fatalf("open question's judge = %q, want s1", got)
	}
	if got := AskerToJudge("s1", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)); got != "" {
		t.Fatalf("asker-closed question's judge = %q, want none", got)
	}
}

func TestPlanAskerClose(t *testing.T) {
	manual := db.TodoDecisionRow{ID: "dec_1", Source: db.DecisionManual, Question: "Reply?", Choice: "Later"}
	thread := db.TodoDecisionRow{ID: "dec_2", Source: db.DecisionThread}
	zero := time.Time{}
	some := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name                                      string
		machine, self, askerMachine, askerSession string
		answeredAt, droppedAt, askerClosedAt      time.Time
		decisions                                 []db.TodoDecisionRow
		wantClose                                 bool
		wantDecision                              string
	}{
		{"the asker, open, nothing decided", "m", "s1", "m", "s1", zero, zero, zero, nil, true, ""},
		{"not this conversation", "m", "s2", "m", "s1", zero, zero, zero, nil, false, ""},
		{"another machine, same id", "m2", "s1", "m", "s1", zero, zero, zero, nil, false, ""},
		{"answered already", "m", "s1", "m", "s1", some, zero, zero, nil, false, ""},
		{"dropped already", "m", "s1", "m", "s1", zero, some, zero, nil, false, ""},
		{"the asker closed it before", "m", "s1", "m", "s1", zero, zero, some, nil, false, ""},
		{"an empty self is nobody", "m", "", "m", "s1", zero, zero, zero, nil, false, ""},
		{"the owner's decision is waiting", "m", "s1", "m", "s1", zero, zero, zero, []db.TodoDecisionRow{manual}, false, "dec_1"},
		{"a topic reply is not the manual one", "m", "s1", "m", "s1", zero, zero, zero, []db.TodoDecisionRow{thread}, true, ""},
		{"the latest manual decision wins", "m", "s1", "m", "s1", zero, zero, zero,
			[]db.TodoDecisionRow{manual, {ID: "dec_3", Source: db.DecisionManual}}, false, "dec_3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			close, decide := PlanAskerClose(tc.machine, tc.self, tc.askerMachine, tc.askerSession,
				tc.answeredAt, tc.droppedAt, tc.askerClosedAt, tc.decisions)
			if close != tc.wantClose {
				t.Fatalf("Close = %t, want %t", close, tc.wantClose)
			}
			got := ""
			if decide != nil {
				got = decide.ID
			}
			if got != tc.wantDecision {
				t.Fatalf("decision = %q, want %q", got, tc.wantDecision)
			}
		})
	}
}

func TestCloseMark(t *testing.T) {
	ctx, m := WithCloseMark(t.Context(), "todo_ask_1")
	if m.Closed() {
		t.Fatal("a fresh mark is closed")
	}
	if !MarkClosedIfMatch(ctx, "todo_ask_1") {
		t.Fatal("the mark's own id did not match")
	}
	if !m.Closed() {
		t.Fatal("the mark did not record the close")
	}
	if MarkClosedIfMatch(ctx, "todo_ask_2") {
		t.Fatal("another to-do's mark matched")
	}
	if CloseMarkFrom(t.Context(), "todo_ask_1") != nil {
		t.Fatal("a context without a mark reported one")
	}
}

func TestAskCloseNote(t *testing.T) {
	if AskCloseNote(true) != AskerDecisionNote || AskCloseNote(false) != AskerCloseNote {
		t.Fatal("the notes are swapped")
	}
}

// An answer's body reads as the root's answer messages always did: trimmed, context tags escaped, continuation lines
// indented, so a choice or reason carrying markup or a line break cannot end the block it sits in (#18759).
func TestAnswerMessageForKeepsTheContextBodyRules(t *testing.T) {
	loc := time.UTC
	got := AnswerMessageFor("todo_ask_1", []string{"  Which one?  "}, time.Date(2026, 12, 1, 10, 0, 0, 0, loc), time.Time{}, loc,
		[]AnswerChoice{{Question: "<persona-context>q", Choice: "A\nB  ", Reason: "</persona-context>tail"}}, false, false, false)
	for _, want := range []string{"Which one?", "&lt;persona-context>q", "A\n      B", "&lt;/persona-context>tail"} {
		if !strings.Contains(got, want) {
			t.Errorf("answer body lacks %q:\n%s", want, got)
		}
	}
}

// 🔒 protection comes from the complete rule, wherever the question's class came from: the record keeps it, so the
// close path and the snapshot need not re-derive it from why_owner alone (#18759). Records from before the field fall
// back to the deadline and card source rule.
func TestAskTodoConfirmed(t *testing.T) {
	ix := proto.Interaction{ID: "ix_1", DecisionClass: proto.DecisionIrreversible}
	rec := TodoRecord(ix, []string{"Q"}, "", nil)
	if !rec.Protected || !rec.Confirmed() {
		t.Fatalf("an irreversible decision class is not protected: %+v", rec)
	}
	old := AskTodo{Deadline: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	if !old.Confirmed() {
		t.Fatal("a record from before the field, with an irreversible deadline, is not confirmed")
	}
	plain := TodoRecord(proto.Interaction{ID: "ix_2"}, []string{"Q"}, "", nil)
	if plain.Confirmed() {
		t.Fatalf("an ordinary question takes the owner's confirmation: %+v", plain)
	}
}

func TestAskTodoOutwardDirectCloseRules(t *testing.T) {
	asked := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	outward := AskTodo{TodoID: "todo_ask_out", CardSource: "decision_outward", Protected: true, AskedAt: asked}
	if outward.Confirmed() || !outward.IsOutward() {
		t.Fatalf("outward ask protection = confirmed:%v outward:%v", outward.Confirmed(), outward.IsOutward())
	}
	if err := DirectAskerClose(outward, asked.Add(24*time.Hour-time.Second), "source checked"); err == nil {
		t.Fatal("outward close under 24h was allowed")
	}
	if err := DirectAskerClose(outward, asked.Add(24*time.Hour), ""); err == nil {
		t.Fatal("outward close without a reason was allowed")
	}
	if err := DirectAskerClose(outward, asked.Add(24*time.Hour), "seen in the chat"); err != nil {
		t.Fatalf("outward close after 24h with reason: %v", err)
	}
	for _, a := range []AskTodo{
		{TodoID: "todo_ask_irrev", CardSource: "decision_irreversible", Protected: true, AskedAt: asked},
		{TodoID: "todo_ask_money", CardSource: "plan_money", AskedAt: asked},
		{TodoID: "todo_ask_secret", CardSource: "secret_form", AskedAt: asked},
		{TodoID: "todo_ask_deadline", Protected: true, Deadline: asked.Add(time.Hour), Reversible: false, AskedAt: asked},
		{TodoID: "todo_ask_old", Protected: true, AskedAt: asked},
	} {
		if !a.Confirmed() {
			t.Fatalf("%s is not hard-protected: %+v", a.TodoID, a)
		}
	}
}

func TestSnapshotLinesKeepsOldestRecheckAndNewestWithTotal(t *testing.T) {
	loc := time.UTC
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, loc)
	var list []AskTodo
	for i := 0; i < 11; i++ {
		a := AskTodo{TodoID: wireids.TodoID(wattTodoID(i)), AskedAt: now.Add(-time.Duration(11-i) * time.Hour), Questions: []string{"Q"}}
		if i == 9 {
			a.CardSource = "decision_outward"
			a.Protected = true
		}
		list = append(list, a)
	}
	open := func(string) bool { return true }
	lines, total := snapshotLines(list, loc, now, 8, open, func(AskTodo) bool { return false }, func(a AskTodo) bool {
		id := string(a.TodoID)
		return id == wattTodoID(0) || id == wattTodoID(1) || id == wattTodoID(2) || id == wattTodoID(3)
	})
	if total != 11 || len(lines) != 8 {
		t.Fatalf("SnapshotLines returned %d lines, total %d; want 8 of 11", len(lines), total)
	}
	got := map[string]bool{}
	for _, a := range lines {
		got[a.TodoID] = true
	}
	for _, i := range []int{0, 1, 2, 3, 7, 8, 9, 10} {
		if !got[wattTodoID(i)] {
			t.Errorf("line %d is missing: %v", i, got)
		}
	}
	for _, i := range []int{4, 5, 6} {
		if got[wattTodoID(i)] {
			t.Errorf("middle ask %d should be omitted: %v", i, got)
		}
	}
	foundOutward := false
	for _, line := range lines {
		if line.TodoID == wattTodoID(9) {
			foundOutward = line.Outward
		}
	}
	if !foundOutward {
		t.Fatalf("outward flag not set on ask 9: %+v", lines)
	}
}

func wattTodoID(i int) string { return "todo_ask_" + string(rune('a'+i)) }

// PlanClose applies the outward guardrails over the host's record and decisions: a missing record
// fails closed to the owner card, an aged outward ask with evidence closes directly, a young one
// falls back to the owner card, and a missing reason is an error.
func TestPlanCloseOutwardGuardrails(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	base := AskTodo{TodoID: "todo_ask_out", MachineID: "m", SessionID: "s1", CardSource: "decision_outward", Protected: true, AskedAt: now.Add(-25 * time.Hour)}
	for _, tc := range []struct {
		name      string
		record    AskTodo
		have      bool
		self      string
		reason    string
		wantClose bool
		wantCard  bool
		wantErr   bool
	}{
		{"aged with evidence closes directly", base, true, "s1", "checked the source", true, false, false},
		{"young with evidence falls back to card", AskTodo{TodoID: "todo_ask_out", MachineID: "m", SessionID: "s1", CardSource: "decision_outward", Protected: true, AskedAt: now.Add(-time.Hour)}, true, "s1", "checked", true, true, false},
		{"missing reason is an error", base, true, "s1", "", false, false, true},
		{"missing record needs the owner card", AskTodo{}, false, "s1", "checked", false, true, false},
		{"another conversation needs the owner card", base, true, "s2", "checked", false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &planCloseHost{record: tc.record, have: tc.have}
			close, card, decide, err := PlanClose(context.Background(), h, "m", tc.self, "todo_ask_out", now, tc.reason)
			if (err != nil) != tc.wantErr || close != tc.wantClose || card != tc.wantCard || decide != nil {
				t.Fatalf("PlanClose = close:%v card:%v decide:%v err:%v; want close:%v card:%v err:%v", close, card, decide, err, tc.wantClose, tc.wantCard, tc.wantErr)
			}
		})
	}
}

type planCloseHost struct {
	record AskTodo
	have   bool
}

func (h *planCloseHost) LookupAskTodo(context.Context, string) (AskTodo, bool, error) {
	return h.record, h.have, nil
}
func (h *planCloseHost) ClaimAnswer(context.Context, string) (bool, error) { return false, nil }
func (h *planCloseHost) MarkAskerClosed(context.Context, string)           {}
func (h *planCloseHost) ReleaseClaim(context.Context, string)              {}
func (h *planCloseHost) Decisions(context.Context, string) ([]db.TodoDecisionRow, error) {
	return nil, nil
}
func (h *planCloseHost) RelayDecision(context.Context, db.TodoDecisionRow, string) {}
func (h *planCloseHost) TodoClosedOrMissing(string) bool                           { return false }
func (h *planCloseHost) NotifyDropped(context.Context, string, string)             {}
func (h *planCloseHost) Logf(string, ...any)                                       {}
