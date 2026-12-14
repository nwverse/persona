//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// TestAskUserGrantsExecuteOnlyForExplicitOwnerOption pins ③: an ask_user option carrying grants_execute records a
// strict-gate decision with the todo:decision@ provenance the read-only continuation gate accepts; ordinary options
// and free-text answers never grant.
func TestAskUserGrantsExecuteOnlyForExplicitOwnerOption(t *testing.T) {
	ctx := t.Context()
	database, err := db.Open(ctx, newMigratedDatabase(t, db.ManagerSet), db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	e, todo, _ := setupHandoffFixture(t, database, "codex", "codex", "plan", proto.Session{
		SessionID: "agent01", Status: proto.StatusIdle, State: proto.StateIdle,
	})
	question := "Start writable work now?"
	ix := proto.Interaction{
		ID: "ix_grant_1", MachineID: "box", SessionID: "agent01", Kind: proto.IxQuestion, ToolName: "ask_user",
		TodoID: wireids.TodoID(todo.ID), CreatedAt: time.Now().UTC(),
		Questions: []proto.Question{{Question: question, Options: []proto.QuestionOption{
			{Label: "Read only", Description: "keep investigating"},
			{Label: "Start writable", GrantsExecute: true},
		}}},
	}
	res := proto.Resolution{Answers: map[string]string{question: "Start writable"}}
	e.s.cardDecisions(ctx, ix, res, "resolved")
	rows, err := database.ListTodoDecisions(ctx, todo.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	var grant *db.TodoDecisionRow
	for i := range rows {
		if rows[i].Choice == "Start writable" {
			grant = &rows[i]
		}
	}
	if grant == nil {
		t.Fatalf("grant decision missing: %+v", rows)
	}
	if !grant.GrantsExecute || grant.Source != db.DecisionCard || grant.SourceMachine != "box" || grant.SourceSession != "agent01" {
		t.Fatalf("grant provenance wrong: %+v", grant)
	}
	if !strings.HasPrefix(grant.SourceMessage, askDecisionPrefix) {
		t.Fatalf("source message %q lacks the decision-round prefix", grant.SourceMessage)
	}
	// The strict gate accepts the row for the linked predecessor.
	pred, ok := e.s.todoPredecessor(ctx, todo)
	if !ok || !e.s.validContinuationDecision(ctx, todo, pred, grant.ID, time.Now().Add(time.Hour)) {
		t.Fatalf("the ask_user grant failed the strict continuation gate: pred=%+v", pred)
	}

	// A plain option on another card records no grant.
	plain := proto.Interaction{
		ID: "ix_plain_1", MachineID: "box", SessionID: "agent01", Kind: proto.IxQuestion, ToolName: "ask_user",
		TodoID: wireids.TodoID(todo.ID), CreatedAt: time.Now().UTC(),
		Questions: []proto.Question{{Question: "Which branch?", Options: []proto.QuestionOption{{Label: "main"}, {Label: "feat"}}}},
	}
	e.s.cardDecisions(ctx, plain, proto.Resolution{Answers: map[string]string{"Which branch?": "main"}}, "resolved")
	rows, _ = database.ListTodoDecisions(ctx, todo.ID, false)
	for _, r := range rows {
		if r.SourceMessage == "ix_plain_1" && r.GrantsExecute {
			t.Fatal("an ordinary ask_user option gained execute authority")
		}
	}
}

// TestParseAskUserRejectsGrantsOnSensitiveActions pins the safety half of ③: grants_execute cannot launder spending,
// outward/irreversible or internal-scope owner gates.
func TestParseAskUserRejectsGrantsOnSensitiveActions(t *testing.T) {
	cases := []struct {
		name string
		args string
		want string
	}{
		{"spending", `{"owner_action":"spending","questions":[{"question":"Pay?","options":[{"label":"Yes","grants_execute":true},{"label":"No"}]}]}`, "grants_execute"},
		{"irreversible", `{"why_owner":"irreversible","questions":[{"question":"Delete?","options":[{"label":"Yes","grants_execute":true},{"label":"No"}]}]}`, "grants_execute"},
		{"internal", `{"decision_scope":"internal","questions":[{"question":"Do it?","options":[{"label":"Yes","grants_execute":true},{"label":"No"}]}]}`, "grants_execute"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, _, err := parseAskUserArgs([]byte(tc.args), time.Now()); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err=%v want containing %q", err, tc.want)
			}
		})
	}
	// A normal owner decision grant option parses.
	ok := `{"why_owner":"acceptance","questions":[{"question":"Start writable?","options":[{"label":"Yes","grants_execute":true},{"label":"No"}]}]}`
	if _, _, _, err := parseAskUserArgs([]byte(ok), time.Now()); err != nil {
		t.Fatalf("ordinary owner grant rejected: %v", err)
	}
}

// TestAskUserOwnerWaitRegistersAndClears pins ②: a task-bound ask_user card is recorded as the task's owner wait with
// the card id, and answering that exact card clears it (a dismiss does not).
func TestAskUserOwnerWaitRegistersAndClears(t *testing.T) {
	s, _, todo := newSupervisedService(t)
	ctx := context.Background()
	s.registerAskUserOwnerWait(ctx, todo.ID, "ix_wait_1", "Choose the approach")
	cur := todoNow(s, todo.ID)
	if cur.Supervision.Waits == nil || cur.Supervision.Waits.InteractionID != "ix_wait_1" {
		t.Fatalf("owner wait not registered: %+v", cur.Supervision.Waits)
	}
	// The wait suppresses routine stalled delivery.
	g := superviseSignal{Todo: todo.ID, Kind: sigStalled}
	if !routineSupervisionSuppressed(cur, g, time.Now()) {
		t.Fatal("registered ask_user owner wait did not suppress routine stall")
	}
	// A dismiss leaves the wait for re-ask/expiry handling.
	ix := proto.Interaction{ID: "ix_wait_1", Kind: proto.IxQuestion, ToolName: "ask_user", TodoID: wireids.TodoID(todo.ID)}
	if s.clearAskUserOwnerWait(ctx, ix, proto.Resolution{Dismiss: true}) {
		t.Fatal("dismiss cleared the owner wait")
	}
	if todoNow(s, todo.ID).Supervision.Waits == nil {
		t.Fatal("dismiss unexpectedly cleared the owner wait")
	}
	// A real answer through the decision-record path clears the bound wait and raises the supervisor wake signal.
	answer := proto.Resolution{Answers: map[string]string{"Q": "A"}}
	s.recordCardTodoDecisions(ctx, ix, answer)
	if todoNow(s, todo.ID).Supervision.Waits != nil {
		t.Fatal("owner wait survived the card answer")
	}
	// sigOwnerWords keeps its event key in the pending id (todo|owner_words@<key>), so scan the book.
	s.supervise.mu.Lock()
	var woke bool
	for id, g := range s.supervise.pending {
		if strings.HasPrefix(id, todo.ID+"|"+sigOwnerWords) && strings.Contains(g.Key, "ix_wait_1") {
			woke = true
		}
	}
	s.supervise.mu.Unlock()
	if !woke {
		t.Fatal("the answered card did not raise the supervisor owner_words wake")
	}
	// A different card cannot clear this wait.
	s.registerAskUserOwnerWait(ctx, todo.ID, "ix_wait_2", "Another question")
	other := proto.Interaction{ID: "ix_other", Kind: proto.IxQuestion, ToolName: "ask_user", TodoID: wireids.TodoID(todo.ID)}
	if s.clearAskUserOwnerWait(ctx, other, proto.Resolution{Answers: map[string]string{"Q": "A"}}) {
		t.Fatal("a different card cleared the bound wait")
	}
}

// TestBindExplicitAskTodoRejectsUnknownOrUnauthorized pins the explicit todo_id contract.
func TestBindExplicitAskTodoRejectsUnknownOrUnauthorized(t *testing.T) {
	s, _, todo := newSupervisedService(t)
	ctx := context.Background()
	if id, ok := s.bindExplicitAskTodo(ctx, "box", "conv1", todo.ID); !ok || id != todo.ID {
		t.Fatalf("owner/supervisor should bind its task: %q %v", id, ok)
	}
	if _, ok := s.bindExplicitAskTodo(ctx, "box", "conv1", "todo_does_not_exist"); ok {
		t.Fatal("unknown todo must not bind")
	}
	if _, ok := s.bindExplicitAskTodo(ctx, "box", "conv1", "  "); ok {
		t.Fatal("blank todo_id must not bind")
	}
	// The task's own active agent session may bind even when it is not the reviewer conversation.
	agent := todo.Agents[0]
	if id, ok := s.bindExplicitAskTodo(ctx, agent.MachineID, agent.SessionID, todo.ID); !ok || id != todo.ID {
		t.Fatalf("the task's own agent should bind its task: %q %v", id, ok)
	}
	// An unrelated session on another machine is refused.
	if _, ok := s.bindExplicitAskTodo(ctx, "other-machine", "other-session", todo.ID); ok {
		t.Fatal("an unrelated session must not bind the task")
	}
}
