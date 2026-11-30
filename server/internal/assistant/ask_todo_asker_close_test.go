package assistant

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// newAskerEnv is newAskTodoEnv without the direction tree's timers: the closes here would schedule its refresh, which
// would then run on into later tests that change the package's test variables (askClaimHold).
func newAskerEnv(t *testing.T, st Store) *askTodoEnv {
	t.Helper()
	e := newAskTodoEnv(t, st)
	noDirectionsTimers(e.s)
	return e
}

// The asking conversation closes its question's to-do itself (#18759): the user answered in the chat, or later work
// overtook it. It is not told the question was dropped, the tool says to give the reason in the reply, and the record
// keeps that the asker closed it.
func TestAskTodoClosedByItsAskerTellsNothing(t *testing.T) {
	e := newAskerEnv(t, nil)
	e.expire()
	todo := e.onlyAskTodo()
	res, err := runJSON(t, e.s, "c1x1x1", "todo_complete", map[string]any{"id": todo.ID})
	if err != nil || !strings.HasPrefix(res, "Completed: ") || !strings.Contains(res, `no "dropped" message follows`) {
		t.Fatalf("todo_complete: %q, %v", res, err)
	}
	if got, _ := e.s.todoNow(todo.ID); got.DoneAt == nil {
		t.Fatal("the to-do is still open")
	}
	time.Sleep(100 * time.Millisecond) // a dropped notice would have gone by now
	if got := e.told("c1x1x1"); len(got) != 0 {
		t.Fatalf("the asker was told %q", got)
	}
	if a, ok := e.s.askTodoOf(context.Background(), todo.ID); !ok || a.AskerClosedAt.IsZero() || !a.DroppedAt.IsZero() {
		t.Fatalf("record %+v", a)
	}
	if _, again := e.s.claimAskTodo(context.Background(), todo.ID, false); again {
		t.Fatal("a later close could still tell the asker it was dropped")
	}
}

// Closed by another conversation (or by hand), the asker is still told once that the question was dropped, as before.
func TestAskTodoClosedByAnotherConversationTellsTheAsker(t *testing.T) {
	e := newAskerEnv(t, nil)
	e.expire()
	todo := e.onlyAskTodo()
	res, err := runJSON(t, e.s, "m1", "todo_complete", map[string]any{"id": todo.ID})
	if err != nil || !strings.HasPrefix(res, "Completed: ") || strings.Contains(res, `no "dropped" message follows`) {
		t.Fatalf("todo_complete: %q, %v", res, err)
	}
	waitFor(t, "the dropped notice", func() bool { return len(e.told("c1x1x1")) > 0 })
	if got := e.told("c1x1x1"); len(got) != 1 || !strings.Contains(got[0], "没有在待办里给答案") {
		t.Fatalf("told %q, want one dropped notice", got)
	}
	if a, _ := e.s.askTodoOf(context.Background(), todo.ID); !a.AskerClosedAt.IsZero() {
		t.Fatalf("record %+v marks the asker's close", a)
	}
}

// A question asked as irreversible is never closed on the asking conversation's own judgment: the owner confirms on
// the phone. Declined, nothing changes and the record is not marked; allowed, it closes and tells nothing.
func TestIrreversibleAskTodoClosedByItsAskerTakesConfirmation(t *testing.T) {
	e := newAskerEnv(t, nil)
	e.expire()
	todo := e.onlyAskTodo()
	b := &e.s.askTodos
	b.mu.Lock()
	i := slices.IndexFunc(b.list, func(a askTodo) bool { return a.TodoID == todo.ID })
	b.list[i].Deadline, b.list[i].Reversible = time.Now().Add(time.Hour).UTC(), false
	b.mu.Unlock()

	shown := make(chan proto.Interaction, 1)
	go answerArchiveCard(t, e.s, false, shown)
	if res, err := runJSON(t, e.s, "c1x1x1", "todo_complete", map[string]any{"id": todo.ID}); err != nil || !strings.Contains(res, "declined") {
		t.Fatalf("declined: %q, %v", res, err)
	}
	if card := <-shown; card.ToolName != "todo_complete" || card.SessionID != "c1x1x1" || card.Summary != i18n.T(e.s.lang(context.Background()), "assistant-todos.question_close_card", i18n.Args{"title": todo.Title}) {
		t.Fatalf("card %+v", card)
	}
	if got, _ := e.s.todoNow(todo.ID); got.DoneAt != nil {
		t.Fatal("closed though declined")
	}
	if a, _ := e.s.askTodoOf(context.Background(), todo.ID); !a.AskerClosedAt.IsZero() {
		t.Fatalf("record %+v marked though declined", a)
	}

	go answerArchiveCard(t, e.s, true, shown)
	if res, err := runJSON(t, e.s, "c1x1x1", "todo_complete", map[string]any{"id": todo.ID}); err != nil || !strings.HasPrefix(res, "Completed: ") {
		t.Fatalf("allowed: %q, %v", res, err)
	}
	<-shown
	if got, _ := e.s.todoNow(todo.ID); got.DoneAt == nil {
		t.Fatal("still open though allowed")
	}
	time.Sleep(100 * time.Millisecond)
	if got := e.told("c1x1x1"); len(got) != 0 {
		t.Fatalf("the asker was told %q", got)
	}
}

// The snapshot line says when the owner wrote in the asking conversation after the question was asked (only there,
// only after), and which questions were asked as irreversible.
func TestAskTodoSnapshotMarksTheUserWritingSince(t *testing.T) {
	e := newAskerEnv(t, nil)
	ctx := context.Background()
	e.expire()
	todo := e.onlyAskTodo()
	asked := func() askedMarks {
		t.Helper()
		list := e.s.snapshotAsked(ctx)
		if len(list) != 1 || list[0].TodoID != todo.ID {
			t.Fatalf("snapshot asked %+v", list)
		}
		return askedMarks{list[0].UserSince, list[0].Irreversible}
	}
	if got := asked(); got.userSince || got.irreversible {
		t.Fatalf("fresh question: %+v", got)
	}
	a, _ := e.s.askTodoOf(ctx, todo.ID)
	e.s.recordSessionUserMessageAt(ctx, "server", "c1x1x1", a.AskedAt.Add(-time.Minute)) // before it was asked
	e.s.recordSessionUserMessageAt(ctx, "server", "m1", a.AskedAt.Add(time.Minute))      // another conversation
	if got := asked(); got.userSince {
		t.Fatal("marked by a message before the question or in another conversation")
	}
	e.s.recordSessionUserMessageAt(ctx, "server", "c1x1x1", a.AskedAt.Add(time.Minute))
	if got := asked(); !got.userSince {
		t.Fatal("not marked after the owner wrote in the asking conversation")
	}
	b := &e.s.askTodos
	b.mu.Lock()
	i := slices.IndexFunc(b.list, func(a askTodo) bool { return a.TodoID == todo.ID })
	b.list[i].CardSource = cardDecisionIrreversible
	b.mu.Unlock()
	if got := asked(); !got.irreversible {
		t.Fatal("an irreversible question is not marked")
	}
}

// askedMarks are the marks the snapshot line of one question carries.
type askedMarks struct{ userSince, irreversible bool }

// The mark comes from the persisted engagement record: a new assistant on the same database still sees that the owner
// wrote in the asking conversation after the question.
func TestAskTodoSnapshotMarkSurvivesARestart(t *testing.T) {
	database := todoTestDB(t)
	e := newAskerEnv(t, database)
	ctx := context.Background()
	e.expire()
	todo := e.onlyAskTodo()
	a, _ := e.s.askTodoOf(ctx, todo.ID)
	e.s.recordSessionUserMessageAt(ctx, "server", "c1x1x1", a.AskedAt.Add(time.Minute))
	again := newAskerEnv(t, database)
	list := again.s.snapshotAsked(ctx)
	if len(list) != 1 || list[0].TodoID != todo.ID || !list[0].UserSince {
		t.Fatalf("after a restart: %+v", list)
	}
}

// irreversible counts only what the question said: a deadline marked not reversible, or why it needs the owner
// (irreversible, money, something others see). A question that said nothing either way is not one.
func TestAskTodoIrreversible(t *testing.T) {
	at := time.Now()
	for _, c := range []struct {
		a    askTodo
		want bool
	}{
		{askTodo{}, false},
		{askTodo{Deadline: at, Reversible: true}, false},
		{askTodo{Deadline: at}, true},
		{askTodo{CardSource: cardDecisionIrreversible}, true},
		{askTodo{CardSource: cardPlanMoney}, true},
		{askTodo{CardSource: cardDecisionOutward}, true},
		{askTodo{CardSource: cardDecisionDirection}, false},
	} {
		if got := c.a.irreversible(); got != c.want {
			t.Errorf("%+v: irreversible %t, want %t", c.a, got, c.want)
		}
	}
}

// Closed by another conversation, an irreversible question still takes the owner's confirmation: only the asker is
// spared the "dropped" notice, nobody is spared the confirmation.
func TestIrreversibleAskTodoClosedByAnotherConversationTakesConfirmation(t *testing.T) {
	e := newAskerEnv(t, nil)
	e.expire()
	todo := e.onlyAskTodo()
	b := &e.s.askTodos
	b.mu.Lock()
	i := slices.IndexFunc(b.list, func(a askTodo) bool { return a.TodoID == todo.ID })
	b.list[i].CardSource = cardDecisionIrreversible
	b.mu.Unlock()
	shown := make(chan proto.Interaction, 1)
	go answerArchiveCard(t, e.s, false, shown)
	if res, err := runJSON(t, e.s, "m1", "todo_complete", map[string]any{"id": todo.ID}); err != nil || !strings.Contains(res, "declined") {
		t.Fatalf("declined: %q, %v", res, err)
	}
	if card := <-shown; card.ToolName != "todo_complete" || card.SessionID != "m1" {
		t.Fatalf("card %+v", card)
	}
	if got, _ := e.s.todoNow(todo.ID); got.DoneAt != nil {
		t.Fatal("closed though declined")
	}
}

// Only the asking conversation's own snapshot marks its question as its own: another conversation reads the question
// without the mark (and without "the user wrote here since"), so it is not told to judge and close it.
func TestAskTodoSnapshotMarksOnlyTheAskersOwn(t *testing.T) {
	e := newAskerEnv(t, nil)
	ctx := context.Background()
	e.expire()
	todo := e.onlyAskTodo()
	a, _ := e.s.askTodoOf(ctx, todo.ID)
	e.s.recordSessionUserMessageAt(ctx, "server", "c1x1x1", a.AskedAt.Add(time.Minute))
	e.s.snapshotStale()
	mine := e.s.contextSnapshotFor(ctx, "", "server", "c1x1x1", false, nil)
	if !strings.Contains(mine, todo.ID) || !strings.Contains(mine, "本对话问的，之后用户在本对话里说过话") {
		t.Fatalf("the asker's snapshot:\n%s", mine)
	}
	for _, c := range [][2]string{{"server", "m1"}, {"mac", "c1x1x1"}} { // another conversation; the same id on another machine
		if other := e.s.contextSnapshotFor(ctx, "", c[0], c[1], false, nil); !strings.Contains(other, todo.ID) || strings.Contains(other, "本对话问的，") {
			t.Fatalf("%v's snapshot:\n%s", c, other)
		}
	}
	if none := e.s.contextSnapshot(ctx, "", false, nil); strings.Contains(none, "本对话问的，") {
		t.Fatalf("a snapshot for no known conversation:\n%s", none)
	}
}

// The asker's close claims the question as an answer does: while a deadline default (or an owner's answer) holds it,
// the close changes nothing and says so; the default's own message stays the only one.
func TestAskTodoAskerCloseWaitsForADefaultInFlight(t *testing.T) {
	e := newAskerEnv(t, nil)
	ctx := context.Background()
	e.expire()
	todo := e.onlyAskTodo()
	if _, claimed := e.s.claimAskTodo(ctx, todo.ID, true); !claimed { // as the deadline sweep claims its default
		t.Fatal("no claim")
	}
	res, err := runJSON(t, e.s, "c1x1x1", "todo_complete", map[string]any{"id": todo.ID})
	if err != nil || !strings.HasPrefix(res, "Nothing changed") {
		t.Fatalf("todo_complete during a claim: %q, %v", res, err)
	}
	if got, _ := e.s.todoNow(todo.ID); got.DoneAt != nil {
		t.Fatal("closed while a default was being sent")
	}
	if a, _ := e.s.askTodoOf(ctx, todo.ID); !a.AskerClosedAt.IsZero() {
		t.Fatalf("record %+v", a)
	}
}

// A claim the asker's close took and could not finish (its save failed, or the to-do went meanwhile) is given back, and
// a to-do someone else closed or deleted meanwhile still tells the asker it was dropped.
func TestAskTodoAskerCloseThatFailsGivesTheQuestionBack(t *testing.T) {
	e := newAskerEnv(t, nil)
	ctx := context.Background()
	e.expire()
	todo := e.onlyAskTodo()
	if _, claimed, err := e.s.claimAskTodoChecked(ctx, todo.ID, true, false); err != nil || !claimed {
		t.Fatalf("claim: %t %v", claimed, err)
	}
	e.must("DELETE", "/api/v1/todos/"+todo.ID, "") // the owner deletes it while the asker's close holds the claim
	time.Sleep(100 * time.Millisecond)
	if got := e.told("c1x1x1"); len(got) != 0 {
		t.Fatalf("told during the claim: %q", got)
	}
	e.s.settleAskClaim(ctx, todo.ID, false) // the asker's close failed: the row is gone
	if _, ok := e.s.todoNow(todo.ID); !ok {
		e.s.askTodoClosed(ctx, todo.ID, todo.Title)
	}
	waitFor(t, "the dropped notice", func() bool { return len(e.told("c1x1x1")) > 0 })
	if got := e.told("c1x1x1"); len(got) != 1 || !strings.Contains(got[0], "没有在待办里给答案") {
		t.Fatalf("told %q, want one dropped notice", got)
	}
}

// After the asker closed its question no deadline default goes, even if the owner reopens the to-do past the deadline:
// the default could contradict the answer the user gave in the chat.
func TestAskTodoDeadlineSkipsAnAskerClosedQuestion(t *testing.T) {
	now := time.Now()
	a := askTodo{Deadline: now.Add(-time.Hour), Reversible: true, Recommends: []string{"Merge"}}
	if !askTodoDeadlineDue(a, now) {
		t.Fatal("an open question past its deadline is not due")
	}
	a.AskerClosedAt = now.Add(-time.Minute)
	if askTodoDeadlineDue(a, now) {
		t.Fatal("a question its asker closed is still due a default")
	}
}

// A question the owner answered, reopened afterwards, is an ordinary to-do to close: nothing to claim or tell.
func TestAskTodoAnsweredAndReopenedClosesAsAnyOther(t *testing.T) {
	e := newAskerEnv(t, nil)
	e.expire()
	todo := e.onlyAskTodo()
	b := &e.s.askTodos
	b.mu.Lock()
	i := slices.IndexFunc(b.list, func(a askTodo) bool { return a.TodoID == todo.ID })
	b.list[i].AnsweredAt = time.Now().UTC()
	b.mu.Unlock()
	res, err := runJSON(t, e.s, "c1x1x1", "todo_complete", map[string]any{"id": todo.ID})
	if err != nil || !strings.HasPrefix(res, "Completed: ") || strings.Contains(res, "dropped") {
		t.Fatalf("todo_complete: %q, %v", res, err)
	}
	if a, _ := e.s.askTodoOf(context.Background(), todo.ID); !a.AskerClosedAt.IsZero() {
		t.Fatalf("record %+v", a)
	}
}

// A decision the owner records while the asker's close holds the claim is kept back by that claim; afterwards the
// close finds it (undeliveredDecision, whenever its request began) and it still goes to the asking conversation, once.
func TestAskTodoDecisionDuringTheAskersCloseStillGoes(t *testing.T) {
	e := newAskerEnv(t, todoTestDB(t))
	ctx := context.Background()
	e.expire()
	todo := e.onlyAskTodo()
	if _, ok, err := e.s.undeliveredDecision(ctx, todo.ID); ok || err != nil {
		t.Fatalf("a decision before any: %t %v", ok, err)
	}
	if _, claimed, err := e.s.claimAskTodoChecked(ctx, todo.ID, true, false); err != nil || !claimed {
		t.Fatalf("claim: %t %v", claimed, err)
	}
	e.must("POST", "/api/v1/todos/"+todo.ID+"/decisions", `{"question":"Merge the release PR now?","choice":"Wait"}`)
	time.Sleep(100 * time.Millisecond)
	if got := e.told("c1x1x1"); len(got) != 0 {
		t.Fatalf("told during the claim: %q", got)
	}
	row, ok, err := e.s.undeliveredDecision(ctx, todo.ID)
	if err != nil || !ok || row.Choice != "Wait" {
		t.Fatalf("undeliveredDecision: %+v %t %v", row, ok, err)
	}
	e.s.settleAskClaim(ctx, todo.ID, false)
	e.s.relayAskDecision(ctx, row, todo.Title)
	waitFor(t, "the owner's answer", func() bool { return len(e.told("c1x1x1")) > 0 })
	if got := e.told("c1x1x1"); len(got) != 1 || !strings.Contains(got[0], "Wait") {
		t.Fatalf("told %q, want the owner's answer once", got)
	}
}

// Closed by its asker and reopened by the owner, the question is the owner's again: no snapshot marks it the asker's to
// judge, and the asker's todo_complete is an ordinary close.
func TestAskTodoReopenedAfterTheAskersCloseIsTheOwnersAgain(t *testing.T) {
	e := newAskerEnv(t, nil)
	ctx := context.Background()
	e.expire()
	todo := e.onlyAskTodo()
	if res, err := runJSON(t, e.s, "c1x1x1", "todo_complete", map[string]any{"id": todo.ID}); err != nil || !strings.Contains(res, `no "dropped" message follows`) {
		t.Fatalf("first close: %q, %v", res, err)
	}
	e.must("PATCH", "/api/v1/todos/"+todo.ID, `{"done":false}`)
	e.s.snapshotStale()
	if snap := e.s.contextSnapshotFor(ctx, "", "server", "c1x1x1", false, nil); !strings.Contains(snap, todo.ID) || strings.Contains(snap, "本对话问的，") {
		t.Fatalf("the reopened question is marked the asker's again:\n%s", snap)
	}
	res, err := runJSON(t, e.s, "c1x1x1", "todo_complete", map[string]any{"id": todo.ID})
	if err != nil || !strings.HasPrefix(res, "Completed: ") || strings.Contains(res, "dropped") {
		t.Fatalf("second close: %q, %v", res, err)
	}
}

// A claim that ran out (a restart cut a close or a send short) no longer hides the question from the snapshot.
func TestAskTodoLapsedClaimShowsTheQuestionAgain(t *testing.T) {
	e := newAskerEnv(t, nil)
	ctx := context.Background()
	e.expire()
	todo := e.onlyAskTodo()
	b := &e.s.askTodos
	b.mu.Lock()
	i := slices.IndexFunc(b.list, func(a askTodo) bool { return a.TodoID == todo.ID })
	b.list[i].ClaimedAt = time.Now().Add(-time.Minute).UTC()
	b.mu.Unlock()
	if list := e.s.snapshotAsked(ctx); len(list) != 0 {
		t.Fatalf("a held claim shows the question: %+v", list)
	}
	b.mu.Lock()
	b.list[i].ClaimedAt = time.Now().Add(-askClaimHold - time.Minute).UTC()
	b.mu.Unlock()
	if list := e.s.snapshotAsked(ctx); len(list) != 1 {
		t.Fatalf("a lapsed claim still hides the question: %+v", list)
	}
}
