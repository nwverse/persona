//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/wireids"
)

// What the extensions are told of the todos (todo_events.go, #5279): todo.changed for a created, deleted or changed
// todo (changes within a second are one), todo.decision for every decision written. All ids are placeholders.

func TestTodoChangedEventsAreCoalescedAndOnlyForWhatMatters(t *testing.T) {
	todoEventStores(t, func(t *testing.T, e *todoEventEnv, _ *db.DB) {
		// Created: told once the second is over, not before.
		a := e.create("发版")
		if got := e.told(); len(got) != 0 {
			t.Fatalf("told inside the second: %+v", got)
		}
		got := e.settle()
		if len(got) != 1 || changedOf(t, got[0]) != (assistantwire.TodoChangedEvent{ID: wireids.TodoID(a.ID), Title: "发版", What: "created"}) {
			t.Fatalf("created: %+v", got)
		}
		var fields map[string]any
		_ = json.Unmarshal(got[0].raw, &fields)
		if len(fields) != 3 { // id, title, what: no thread key for a todo with none
			t.Fatalf("fields: %s", got[0].raw)
		}

		// A burst on one todo (retitle twice, close it) and a second todo made: one event each, as they are at the end.
		e.must("PATCH", "/api/v1/todos/"+a.ID, `{"title":"发版 1.3"}`)
		e.must("PATCH", "/api/v1/todos/"+a.ID, `{"title":"发版 1.3.1"}`)
		e.must("PATCH", "/api/v1/todos/"+a.ID, `{"done":true}`)
		b := e.create("别的事")
		got = e.settle()
		if len(got) != 2 {
			t.Fatalf("a burst: %+v", got)
		}
		first, second := changedOf(t, got[0]), changedOf(t, got[1])
		if first.ID > second.ID {
			first, second = second, first
		}
		byID := map[string]assistantwire.TodoChangedEvent{first.ID.String(): first, second.ID.String(): second}
		if c := byID[a.ID]; c.Title != "发版 1.3.1" || c.What != "updated" || !c.Done {
			t.Fatalf("the changed todo: %+v", c)
		}
		if c := byID[b.ID]; c.Title != "别的事" || c.What != "created" {
			t.Fatalf("the new todo: %+v", c)
		}

		// Notes, and a todo back as it was, are not changes.
		e.must("PATCH", "/api/v1/todos/"+b.ID, `{"notes":"细节"}`)
		e.must("PATCH", "/api/v1/todos/"+b.ID, `{"title":"改一下"}`)
		e.must("PATCH", "/api/v1/todos/"+b.ID, `{"title":"别的事"}`)
		if got = e.settle(); len(got) != 0 {
			t.Fatalf("told of what is not a change: %+v", got)
		}

		// Reopened: a change (it is done no more).
		e.must("PATCH", "/api/v1/todos/"+a.ID, `{"done":false}`)
		if got = e.settle(); len(got) != 1 || changedOf(t, got[0]).ID != wireids.TodoID(a.ID) || changedOf(t, got[0]).Done {
			t.Fatalf("reopened (done is left out): %+v", got)
		}
		if strings.Contains(string(got[0].raw), `"done"`) {
			t.Fatalf("done is left out while the todo is open: %s", got[0].raw)
		}

		// Made and deleted inside one second: the extensions never hear of it.
		c := e.create("转瞬即逝")
		e.must("DELETE", "/api/v1/todos/"+c.ID, "")
		if got = e.settle(); len(got) != 0 {
			t.Fatalf("a todo that came and went: %+v", got)
		}
	})
}

func TestTodoChangedEventsTellTheThreadAndTheDeletion(t *testing.T) {
	todoEventStores(t, func(t *testing.T, e *todoEventEnv, _ *db.DB) {
		a := e.create("发版").ID
		e.settle()
		th := assistantwire.TodoEventThread{Channel: "feishu", ChatID: "oc_example_1", ThreadID: "omt_example_1", Title: "Release 1.3"}

		e.must("PUT", "/api/v1/todos/"+a+"/thread", `{"channel":"feishu","chat_id":"oc_example_1","thread_id":"omt_example_1","title":"Release 1.3"}`)
		got := e.settle()
		if len(got) != 1 {
			t.Fatalf("bound: %+v", got)
		}
		if c := changedOf(t, got[0]); c.ID != wireids.TodoID(a) || c.What != "updated" || c.Title != "发版" || c.Thread == nil || *c.Thread != th {
			t.Fatalf("bound: %+v", c)
		}

		// Only its title changes: still a change to tell.
		e.must("PUT", "/api/v1/todos/"+a+"/thread", `{"channel":"feishu","chat_id":"oc_example_1","thread_id":"omt_example_1","title":"Release 1.3.1"}`)
		if got = e.settle(); len(got) != 1 || changedOf(t, got[0]).Thread.Title != "Release 1.3.1" {
			t.Fatalf("retitled thread: %+v", got)
		}
		// The same binding again is not.
		e.must("PUT", "/api/v1/todos/"+a+"/thread", `{"channel":"feishu","chat_id":"oc_example_1","thread_id":"omt_example_1","title":"Release 1.3.1"}`)
		if got = e.settle(); len(got) != 0 {
			t.Fatalf("the same binding: %+v", got)
		}

		// Unbound: the event has no thread.
		e.must("DELETE", "/api/v1/todos/"+a+"/thread", "")
		if got = e.settle(); len(got) != 1 || changedOf(t, got[0]).Thread != nil {
			t.Fatalf("unbound: %+v", got)
		}

		// Deleted: its last title and thread are in the event.
		e.must("PUT", "/api/v1/todos/"+a+"/thread", `{"channel":"feishu","chat_id":"oc_example_1","thread_id":"omt_example_1","title":"Release 1.3"}`)
		e.must("PATCH", "/api/v1/todos/"+a, `{"title":"发版 1.3"}`)
		e.settle()
		e.must("DELETE", "/api/v1/todos/"+a, "")
		got = e.settle()
		if len(got) != 1 {
			t.Fatalf("deleted: %+v", got)
		}
		if c := changedOf(t, got[0]); c.ID != wireids.TodoID(a) || c.What != "deleted" || c.Title != "发版 1.3" || c.Thread == nil || *c.Thread != th {
			t.Fatalf("deleted: %+v", c)
		}
	})
}

// The todos found when they are loaded are not "created": only what changes after is told, and not before they are loaded.
func TestTodoChangedEventsStartFromTheLoadedTodos(t *testing.T) {
	database := todoTestDB(t)
	before := newTodoEnv(t, database)
	old := before.create("早就有的").ID
	other := before.create("另一件").ID

	e := newTodoEventEnv(t, database)
	if got := e.settle(); len(got) != 0 {
		t.Fatalf("told before anything happened: %+v", got)
	}
	e.list() // loads the todos
	if got := e.settle(); len(got) != 0 {
		t.Fatalf("told of the todos as found: %+v", got)
	}
	e.must("PATCH", "/api/v1/todos/"+old, `{"title":"早就有的，改过"}`)
	got := e.settle()
	if len(got) != 1 {
		t.Fatalf("after loading: %+v", got)
	}
	if c := changedOf(t, got[0]); c.ID != wireids.TodoID(old) || c.What != "updated" || c.ID == wireids.TodoID(other) {
		t.Fatalf("after loading: %+v", c)
	}
}

func TestTodoDecisionEventsFollowEveryDecisionWritten(t *testing.T) {
	database := todoTestDB(t)
	e := newTodoEventEnv(t, database)
	a := e.create("发版").ID
	e.settle()

	// By hand: at once (no waiting for a second), with the decision's own fields and no thread for an unbound todo.
	var res struct{ Decision db.TodoDecisionRow }
	if err := json.Unmarshal(e.must("POST", "/api/v1/todos/"+a+"/decisions", `{"question":"从哪个分支切","choice":"release-1.3","reason":"补丁已经在里面"}`).Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	got := e.told()
	if len(got) != 1 {
		t.Fatalf("a decision by hand: %+v", got)
	}
	d := decisionOf(t, got[0])
	want := assistantwire.TodoEventDecision{ID: assistantwire.TodoEventDecisionID(res.Decision.ID), Question: "从哪个分支切", Choice: "release-1.3", Reason: "补丁已经在里面", Source: "manual"}
	if d.ID != wireids.TodoID(a) || d.Title != "发版" || d.Thread != nil || d.Decision != want {
		t.Fatalf("decision: %+v (want %+v)", d, want)
	}
	var fields map[string]any
	_ = json.Unmarshal(got[0].raw, &fields)
	if len(fields) != 3 { // id, title, decision
		t.Fatalf("fields: %s", got[0].raw)
	}

	// Bound to a thread, and one that supersedes: the thread is in it, and every decision is one event, not merged.
	e.must("PUT", "/api/v1/todos/"+a+"/thread", `{"channel":"feishu","chat_id":"oc_example_1","thread_id":"omt_example_1","title":"Release 1.3"}`)
	e.settle()
	for i, q := range []string{"一", "二", "三"} {
		body := `{"question":"` + q + `","choice":"选` + q + `"`
		if i == 2 {
			body += `,"supersedes_id":"` + res.Decision.ID + `"`
		}
		e.must("POST", "/api/v1/todos/"+a+"/decisions", body+"}")
	}
	got = e.told()
	if len(got) != 3 {
		t.Fatalf("three decisions: %+v", got)
	}
	for i, ev := range got {
		d := decisionOf(t, ev)
		if d.Thread == nil || d.Thread.ThreadID != "omt_example_1" || d.Decision.Question != []string{"一", "二", "三"}[i] {
			t.Fatalf("decision %d: %+v", i, d)
		}
	}
	if decisionOf(t, got[2]).Decision.SupersedesID != assistantwire.TodoEventDecisionID(res.Decision.ID) {
		t.Fatalf("supersedes: %s", got[2].raw)
	}

	// The thread's own reply is a decision like the rest: told, with its source (an extension decides about echoing).
	st := e.s.todoDB()
	_, ok, err := e.s.insertDecision(context.Background(), st, db.TodoDecisionRow{ID: "dec_thread_1", TodoID: a, Question: "回复", Choice: "好",
		Source: db.DecisionThread, CreatedAt: decisionNow()})
	if err != nil || !ok {
		t.Fatalf("insert: %v %v", ok, err)
	}
	got = e.told()
	if len(got) != 1 || decisionOf(t, got[0]).Decision.Source != "thread" {
		t.Fatalf("a decision from the thread: %+v", got)
	}

	// A decision that was not written (the same id again) is not told; marking one superseded is not a new decision.
	if _, ok, _ := e.s.insertDecision(context.Background(), st, db.TodoDecisionRow{ID: "dec_thread_1", TodoID: a, Question: "回复", Choice: "好",
		Source: db.DecisionThread, CreatedAt: decisionNow()}); ok {
		t.Fatal("the same decision was written twice")
	}
	e.must("PATCH", "/api/v1/todos/"+a+"/decisions/"+res.Decision.ID, `{"supersedes_id":""}`)
	if got = e.told(); len(got) != 0 {
		t.Fatalf("told of what was not a new decision: %+v", got)
	}
	// Decisions bump the todo's updated_at, which is no change todo.changed tells.
	if got = e.settle(); len(got) != 0 {
		t.Fatalf("decisions made todo.changed: %+v", got)
	}
}

func TestEventOutboxNilServiceReceiverSafe(t *testing.T) {
	var s Service
	s.tevents.ChangedSoon()
	s.tevents.Decision(db.TodoDecisionRow{})
	s.tevents.Gone(&todobook.Todo{})
	s.tevents.GonePersist(&todobook.Todo{})
	s.tevents.MarksBaseline(nil)
	s.tevents.ArmRecoveredChanged()
	if s.tevents.HasChangedHeld(context.Background()) {
		t.Fatal("nil outbox reported held changed")
	}
	if err := s.tevents.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
}
