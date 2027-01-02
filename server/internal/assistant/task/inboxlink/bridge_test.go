package inboxlink

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
)

// fakeBridgeHost plays the root Service; an unset Host method panics.
type fakeBridgeHost struct {
	Host
	removed     []string
	fileTargets []string
	changed     []string
	createTitle string
	createdFrom []string // source, id, notes, message and promised request of each create
	signals     []supervisequeue.Signal
}

func (h *fakeBridgeHost) CreateFromInbox(_ context.Context, source, inboxID, title, notes, message string, _ db.TodoEdit, _ db.PersonalTodoFieldsEdit, promise *connectorwire.OwnerPromise) (todobook.Todo, bool, error) {
	h.createTitle = title
	request := ""
	if promise != nil {
		request = string(promise.RequestID)
	}
	h.createdFrom = append(h.createdFrom, strings.Join([]string{source, inboxID, notes, message, request}, "|"))
	return todobook.Todo{ID: "todo-" + inboxID, InboxItem: inboxID}, true, nil
}

func (h *fakeBridgeHost) FileItems(_ context.Context, _ string, targets []ledger.BulkTarget, _ time.Time, _ map[string]string) FileResult {
	for _, target := range targets {
		h.fileTargets = append(h.fileTargets, target.ID())
	}
	var changed []record.InboxItem
	for _, id := range h.changed {
		changed = append(changed, record.InboxItem{ID: id})
	}
	return NewFileResult(changed, nil, nil, nil)
}

func (h *fakeBridgeHost) Signal(g supervisequeue.Signal) { h.signals = append(h.signals, g) }

func (h *fakeBridgeHost) RemoveTodo(_ context.Context, todoID string, _ RemoveMode) error {
	h.removed = append(h.removed, todoID)
	return nil
}

func (h *fakeBridgeHost) Logf(string, ...any) {}

func newTestBridge(t *testing.T, ids ...string) (*Bridge, *fakeBridgeHost) {
	t.Helper()
	b := ledger.New(reachCore{}, nil, nil, nil, nil, nil, nil)
	for _, id := range ids {
		b.Publish(id, &record.InboxItem{ID: id, Source: "github", Kind: "mention", Last: "c1", UpdatedAt: time.Now()})
	}
	host := &fakeBridgeHost{}
	return New(nil, nil, NewLinker(b, nil), nil, host), host
}

func TestAddTodosPreservesChangedOrderAndRollsBackUnkept(t *testing.T) {
	bridge, host := newTestBridge(t, "i-a", "i-b", "i-c")
	host.changed = []string{"i-b", "i-a"}

	targets := []TodoTarget{NewTodoTarget("i-a", "", "A"), NewTodoTarget("i-b", "", "B"), NewTodoTarget("i-c", "", "C")}
	_, results, err := bridge.AddTodos(context.Background(), targets, db.TodoEdit{}, db.PersonalTodoFieldsEdit{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range results {
		got = append(got, r.ItemID()+" "+r.Todo().ID)
	}
	if want := []string{"i-b todo-i-b", "i-a todo-i-a"}; !slices.Equal(got, want) {
		t.Fatalf("results = %v, want %v", got, want)
	}
	if len(host.fileTargets) != 3 {
		t.Fatalf("filing targets = %v, want all three", host.fileTargets)
	}
	if len(host.removed) != 1 || host.removed[0] != "todo-i-c" {
		t.Fatalf("rollback removals = %v, want todo-i-c only", host.removed)
	}
}

func bookOf(t *testing.T, rows ...db.TodoRow) *todobook.Book {
	t.Helper()
	book := todobook.New(todobook.NewConfig(todobook.WithConfigNow(time.Now)))
	if _, err := book.LoadInventory(context.Background(), todobook.NewInventoryDeps()); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		book.AddRow(context.Background(), row)
	}
	return book
}

func TestUndoTodosPreservesRequestOrder(t *testing.T) {
	book := bookOf(t, db.TodoRow{ID: "todo-a", InboxItem: "i-a"}, db.TodoRow{ID: "todo-b", InboxItem: "i-b"})
	host := &fakeBridgeHost{}
	bridge := New(book, nil, NewLinker(ledger.New(reachCore{}, nil, nil, nil, nil, nil, nil), nil), nil, host)
	items := []TodoUndo{NewTodoUndo("i-b", "todo-b"), NewTodoUndo("i-a", "todo-a")}
	bridge.UndoTodos(context.Background(), items, time.Now())
	if !slices.Equal(host.fileTargets, []string{"i-b", "i-a"}) || !slices.Equal(host.removed, []string{"todo-b", "todo-a"}) {
		t.Fatalf("reopened %v and removed %v, want the request's order", host.fileTargets, host.removed)
	}
}

// Each case changes one thing about a task whose Agent does get the failures of its PR.
func TestReceivesPRCI(t *testing.T) {
	const url = "https://github.com/example/repo/pull/1"
	now := time.Now()
	waits := func(on assistantwire.WaitKind) *assistantwire.TaskWaitState {
		return &assistantwire.TaskWaitState{WaitingOn: on}
	}
	for name, tc := range map[string]struct {
		change func(*todobook.Todo)
		want   bool
	}{
		"its Agent works":      {func(*todobook.Todo) {}, true},
		"parked on an event":   {func(t *todobook.Todo) { t.WaitingKind, t.WaitState = "external", waits(assistantwire.WaitExternal) }, true},
		"done":                 {func(t *todobook.Todo) { t.DoneAt = &now }, false},
		"did not start":        {func(t *todobook.Todo) { t.StartError = "boom" }, false},
		"in review":            {func(t *todobook.Todo) { t.Phase = assistantwire.TaskPhaseReviewing }, false},
		"waits for the owner":  {func(t *todobook.Todo) { t.WaitState = waits(assistantwire.WaitUser) }, false},
		"waits for a decision": {func(t *todobook.Todo) { t.Supervision = needsUserSupervision(now) }, false},
		"waits for a date":     {func(t *todobook.Todo) { t.WaitingKind = "date" }, false},
	} {
		todo := todobook.Todo{Origin: "main", PRURL: url, Agents: []todobook.TodoAgent{{MachineID: "mac", SessionID: "s1"}}}
		tc.change(&todo)
		if got := ReceivesPRCI(todo, url, true, true); got != tc.want {
			t.Errorf("%s: ReceivesPRCI=%v, want %v", name, got, tc.want)
		}
	}
}

func needsUserSupervision(at time.Time) *todobook.Supervision {
	return &todobook.Supervision{State: todobook.ReviewNeedsUser, Reviews: []todobook.TaskReview{{Verdict: todobook.ReviewNeedsUser, At: at}}}
}

func TestIndexCandidatesFromRepositoryLink(t *testing.T) {
	const url = "https://github.com/example/repo/pull/77"
	idx := NewIndex()
	todo := todobook.Todo{ID: "task-1", PRURL: url, Title: "Ship change", Origin: "main"}
	idx.AddTask(todo, []repository.TaskRepository{{Links: []repository.TaskLink{{Kind: "pull_request", Number: "77", CanonicalURL: url}}}}, nil)
	item := &record.InboxItem{ID: "github:pr77", Source: "github", Kind: "mention", Last: "c1", UpdatedAt: time.Now(), Connector: &assistantwire.InboxConnector{URL: url}}
	matches := idx.Candidates(subjectOf(item))
	if len(matches) != 1 || matches[0].Todo().ID != "task-1" || matches[0].CanonicalURL() != url {
		t.Fatalf("candidates=%+v, want task-1/%s", matches, url)
	}
}

// The same session id on another computer is another Agent, so its chats are not this task's.
func TestIndexChatWriterNeedsTheSameComputer(t *testing.T) {
	const thread = "chat:oc_example"
	feed, ok := outboundvoice.LarkChatFeed(thread)
	if !ok {
		t.Fatalf("%s names no chat", thread)
	}
	spoke := time.Now().Add(-time.Minute)
	item := &record.InboxItem{
		ID: "chat", Source: "larkcli", Kind: "group", Last: "m1", UpdatedAt: time.Now(),
		Group: &assistantwire.InboxGroup{Connector: record.MigratedConnectorID, Thread: thread},
	}
	for machine, want := range map[string]int{"mac-a": 1, "mac-b": 0} {
		idx := NewIndex()
		idx.AddTask(todobook.Todo{ID: "task-1", Agents: []todobook.TodoAgent{{MachineID: "mac-a", SessionID: "s1"}}}, nil, nil)
		idx.AddChatWriter(todobook.SessionRef{MachineID: machine, SessionID: "s1"}, feed, spoke)
		if got := idx.Candidates(subjectOf(item)); len(got) != want {
			t.Fatalf("a chat written from %s matched %+v, want %d tasks", machine, got, want)
		}
	}
}

// The sent archive holds a day of chats, so a row must not walk the tasks again.
func TestIndexChatWriterLooksUpTheAgent(t *testing.T) {
	idx, at := NewIndex(), time.Now()
	agent := func(id string) todobook.SessionRef { return todobook.SessionRef{MachineID: "mac", SessionID: id} }
	idx.AddTask(todobook.Todo{ID: "t1", Agents: []todobook.TodoAgent{{MachineID: "mac", SessionID: "on"}, {MachineID: "mac", SessionID: "off", ReleasedAt: &at}}}, nil, nil)
	idx.AddTask(todobook.Todo{ID: "t2", Agents: []todobook.TodoAgent{{MachineID: "mac", SessionID: "on"}}}, nil, nil)
	if !idx.HasAgent(agent("on")) || idx.HasAgent(agent("off")) || idx.HasAgent(agent("none")) {
		t.Fatal("only an active Agent of a task writes for it")
	}
	idx.AddChatWriter(agent("on"), "chat", at)
	if got := idx.index.chats["chat"]; len(got) != 2 {
		t.Fatalf("chat writers = %v, want both tasks of the Agent", got)
	}
	if n := testing.AllocsPerRun(50, func() { idx.AddChatWriter(agent("on"), "chat", at) }); n != 0 {
		t.Fatalf("a row allocated %v times, want a lookup only", n)
	}
}

func refTo(b *Bridge, id string) (r ledger.Ref) {
	b.links.book.Step(func(s *ledger.Step) { r = s.Ref(s.Item(id)) })
	return r
}

// quietFlows has nothing under way for a dropped item.
type quietFlows struct{ ledger.Flows }

func (quietFlows) Forgotten(string) {}

// A refresh can give the id to another item, or drop it, while the user's answer is on its way.
func TestConfirmTodoUsesTheAnsweredItem(t *testing.T) {
	for name, meanwhile := range map[string]func(*ledger.Book){
		"replaced": func(b *ledger.Book) {
			b.Publish("i1", &record.InboxItem{ID: "i1", Source: "other", Last: "c2",
				Connector: &assistantwire.InboxConnector{URL: "https://example.com/new", OwnerPromise: &connectorwire.OwnerPromise{RequestID: "new"}}})
		},
		"removed": func(b *ledger.Book) { b.Drop("i1") },
	} {
		t.Run(name, func(t *testing.T) {
			items := ledger.New(reachCore{}, quietFlows{}, nil, nil, nil, nil, nil)
			host := &fakeBridgeHost{changed: []string{"i1"}}
			bridge := New(nil, nil, NewLinker(items, nil), nil, host)
			items.Publish("i1", &record.InboxItem{ID: "i1", Source: "larkcli", Last: "c1",
				Connector: &assistantwire.InboxConnector{OwnerPromise: &connectorwire.OwnerPromise{RequestID: "asked"}}})
			answered, note := refTo(bridge, "i1"), "note"
			meanwhile(items)
			if _, err := bridge.ConfirmTodo(t.Context(), answered, suggested(t, "title"), db.PersonalTodoFieldsEdit{}, &note, time.Now()); err != nil {
				t.Fatal(err)
			}
			if want := []string{"larkcli|i1|note|c1|asked"}; !slices.Equal(host.createdFrom, want) {
				t.Fatalf("made from %v, want the answered item %v", host.createdFrom, want)
			}
		})
	}
}

func suggested(t *testing.T, title string) Suggestion {
	t.Helper()
	got, err := ParseSuggestion(title, "")
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestParseSuggestion(t *testing.T) {
	if got := suggested(t, " "+strings.Repeat("x", 250)); got.title != strings.Repeat("x", TodoTitleMax) {
		t.Fatalf("title has %d characters, want %d", len(got.title), TodoTitleMax)
	}
	for _, in := range [][2]string{{"  ", ""}, {"title", "someday soon"}} {
		if _, err := ParseSuggestion(in[0], in[1]); !errors.Is(err, ErrTodoSuggestion) {
			t.Fatalf("ParseSuggestion(%q) = %v, want it refused", in, err)
		}
	}
}

func TestRaiseEventFailureRetiresReadOnlyAndWakesBlocking(t *testing.T) {
	const url = "https://github.com/example/repo/pull/1"
	book := bookOf(t, db.TodoRow{ID: "t1", InboxItem: "i1"})
	ledgerBook := ledger.New(reachCore{}, nil, nil, nil, nil, nil, nil)
	ledgerBook.Publish("i1", &record.InboxItem{ID: "i1", Source: "github", Kind: "mention", Last: "c1", UpdatedAt: time.Now()})
	host := &fakeBridgeHost{}
	events := &fakeEventRemover{}
	bridge := New(book, nil, NewLinker(ledgerBook, nil), events, host)
	event := turns.TaskInboxEvent{ID: "e1", Todo: "t1", Inbox: prompts.SuperviseInbox{Item: "i1", URL: url, PRs: []string{url}}}

	bridge.RaiseEventFailure(context.Background(), event)
	if got := events.removed; len(got) != 1 || got[0] != "e1" {
		t.Fatalf("removed events=%v, want e1", got)
	}
	if len(host.signals) != 0 {
		t.Fatalf("read-only PR event woke supervisor: %v", host.signals)
	}

	ledgerBook.Publish("i1", &record.InboxItem{ID: "i1", Source: "github", Kind: "review_conflict", Last: "c2", UpdatedAt: time.Now()})
	bridge.RaiseEventFailure(context.Background(), event)
	if len(host.signals) != 1 || host.signals[0].Todo != "t1" || host.signals[0].Inbox.ToAgent != "unhandled" {
		t.Fatalf("blocking event signals=%+v, want one unhandled event for its task", host.signals)
	}
}

type fakeEventRemover struct{ removed []string }

func (f *fakeEventRemover) RemoveInboxEvent(_ context.Context, id string) (bool, error) {
	f.removed = append(f.removed, id)
	return true, nil
}
