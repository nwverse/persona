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
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeBridgeHost plays the root Service. calls lists the delivery steps in order; an unset Host method panics.
type fakeBridgeHost struct {
	Host
	removed     []string
	fileTargets []string
	changed     []string
	createTitle string
	createdFrom []string // source, id, notes, message and promised request of each create
	createErr   error
	wakes       []WakeKind

	calls     []string
	stale     bool      // StalePR finds a newer observation
	waiting   *Delivery // what the deployment wait makes of the event
	announced bool      // the PR-status route already announced the change
	machine   string    // the supervisor
	conv      string
	bound     *proto.Session
	device    assistantwire.Device
	onceID    string
	resumed   todobook.Todo
	resumedOn assistantwire.Device
}

func (h *fakeBridgeHost) CreateFromInbox(_ context.Context, source, inboxID, title, notes, message string, _ db.TodoEdit, _ db.PersonalTodoFieldsEdit, promise *connectorwire.OwnerPromise) (todobook.Todo, bool, error) {
	h.createTitle = title
	request := ""
	if promise != nil {
		request = string(promise.RequestID)
	}
	h.createdFrom = append(h.createdFrom, strings.Join([]string{source, inboxID, notes, message, request}, "|"))
	if h.createErr != nil {
		return todobook.Todo{}, false, h.createErr
	}
	return todobook.Todo{ID: "todo-" + inboxID, InboxItem: inboxID}, true, nil
}

func (h *fakeBridgeHost) FileItems(_ context.Context, _ string, targets []ledger.BulkTarget, _ *inboxreconcile.BulkFilter, _ time.Time, _ time.Time, _ map[string]string, _ ...map[string]string) FileResult {
	for _, target := range targets {
		h.fileTargets = append(h.fileTargets, target.ID())
	}
	var changed []record.InboxItem
	for _, id := range h.changed {
		changed = append(changed, record.InboxItem{ID: id})
	}
	return NewFileResult(changed, nil, nil, nil)
}

func (h *fakeBridgeHost) QueueWake(_ context.Context, kind WakeKind, _ supervisequeue.Signal) (bool, error) {
	h.wakes = append(h.wakes, kind)
	return true, nil
}

func (h *fakeBridgeHost) RemoveTodo(_ context.Context, todoID string, _ RemoveMode) error {
	h.removed = append(h.removed, todoID)
	return nil
}

func (h *fakeBridgeHost) StalePR(_ context.Context, _ record.InboxItem, _ todobook.Todo, _ string, mode StalePRMode) (bool, *Delivery) {
	if mode == StalePRModeDeployment() {
		h.calls = append(h.calls, "stale:deployment")
		if h.waiting != nil {
			return false, h.waiting
		}
	} else {
		h.calls = append(h.calls, "stale:read")
	}
	return h.stale, nil
}

func (h *fakeBridgeHost) BoundAgent(_ context.Context, _ todobook.Todo, _, _ string) (bool, proto.Session, assistantwire.Device, string, bool) {
	h.calls = append(h.calls, "bound")
	if h.bound == nil {
		return false, proto.Session{}, assistantwire.Device{}, "no bound Agent", false
	}
	return true, *h.bound, h.device, "", false
}

func (h *fakeBridgeHost) Supervisor(context.Context, todobook.Todo) (string, string, bool) {
	h.calls = append(h.calls, "supervisor")
	return h.machine, h.conv, false
}

func (h *fakeBridgeHost) BudgetForward(_ context.Context, _, _, _ string, _ record.InboxItem, _, envelope string) (string, error) {
	h.calls = append(h.calls, "budget")
	return envelope, nil
}

func (h *fakeBridgeHost) RelayNotice(_ context.Context, phase RelayPhase, _ todobook.Todo, _, _, onceID, _, _, _ string, _ func() bool) (bool, string, bool, bool) {
	switch phase {
	case RelayPhasePeek():
		h.calls = append(h.calls, "relay:peek")
		return false, "", false, h.announced
	case RelayPhaseAnnounce():
		h.calls = append(h.calls, "relay:announce")
		if h.announced {
			return false, "", false, true
		}
	default:
		h.calls = append(h.calls, "relay:direct")
	}
	h.onceID = onceID
	return true, "", false, false
}

func (h *fakeBridgeHost) ResumeAgent(_ context.Context, todo todobook.Todo, device assistantwire.Device, _ proto.Session, _, _, _ string, _ func() bool) error {
	h.calls = append(h.calls, "resume")
	h.resumed, h.resumedOn = todo, device
	return nil
}

func (h *fakeBridgeHost) Logf(string, ...any) {}

// bridgeStore keeps the forward receipts; the bridge reads nothing else from its store here.
type bridgeStore struct {
	platform.Store
	receipts intentStore
}

func (s *bridgeStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	return s.receipts.Setting(ctx, key, out)
}

func (s *bridgeStore) PutSetting(ctx context.Context, key string, v any) error {
	return s.receipts.PutSetting(ctx, key, v)
}

func newTestBridge(t *testing.T, ids ...string) (*Bridge, *fakeBridgeHost) {
	t.Helper()
	b := ledger.New(reachCore{}, nil, nil, nil, nil, nil, nil)
	for _, id := range ids {
		b.Publish(id, &record.InboxItem{ID: id, Source: "github", Kind: "mention", Last: "c1", UpdatedAt: time.Now()})
	}
	host := &fakeBridgeHost{}
	links := NewLinker(b, nil)
	bridge := New(nil, nil, links, nil, nil, nil, host)
	return bridge, host
}

func TestAddTodosPreservesChangedOrderAndRollsBackUnkept(t *testing.T) {
	bridge, host := newTestBridge(t, "i-a", "i-b", "i-c")
	host.changed = []string{"i-b", "i-a"}

	targets := []TodoTarget{
		NewTodoTarget("i-a", "", "A"),
		NewTodoTarget("i-b", "", "B"),
		NewTodoTarget("i-c", "", "C"),
	}
	_, results, undo, err := bridge.AddTodos(context.Background(), targets, db.TodoEdit{}, db.PersonalTodoFieldsEdit{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if got := []string{results[0].ItemID(), results[1].ItemID()}; got[0] != "i-b" || got[1] != "i-a" {
		t.Fatalf("results order = %v, want i-b,i-a", got)
	}
	if results[0].Todo().ID != "todo-i-b" || results[1].Todo().ID != "todo-i-a" {
		t.Fatalf("results carry wrong todos: %+v", results)
	}
	if got := []string{undo[0].ItemID(), undo[1].ItemID(), undo[0].TodoID(), undo[1].TodoID()}; got[0] != "i-b" || got[1] != "i-a" || got[2] != "todo-i-b" || got[3] != "todo-i-a" {
		t.Fatalf("undo order = %v", got)
	}
	if len(host.fileTargets) != 3 {
		t.Fatalf("filing targets = %v, want all three", host.fileTargets)
	}
	if len(host.removed) != 1 || host.removed[0] != "todo-i-c" {
		t.Fatalf("rollback removals = %v, want todo-i-c only", host.removed)
	}
}

func TestUndoTodosPreservesRequestOrder(t *testing.T) {
	book := todobook.New(todobook.NewConfig(todobook.WithConfigNow(time.Now)))
	if _, err := book.LoadInventory(context.Background(), todobook.NewInventoryDeps()); err != nil {
		t.Fatal(err)
	}
	book.AddRow(context.Background(), db.TodoRow{ID: "todo-a", InboxItem: "i-a"})
	book.AddRow(context.Background(), db.TodoRow{ID: "todo-b", InboxItem: "i-b"})
	host := &fakeBridgeHost{}
	bridge := New(book, nil, NewLinker(ledger.New(reachCore{}, nil, nil, nil, nil, nil, nil), nil), nil, nil, nil, host)
	items := []TodoUndo{NewTodoUndo("i-b", "todo-b"), NewTodoUndo("i-a", "todo-a")}
	bridge.UndoTodos(context.Background(), items, time.Now())
	if got := host.fileTargets; len(got) != 2 || got[0] != "i-b" || got[1] != "i-a" {
		t.Fatalf("reopen order = %v, want i-b,i-a", got)
	}
	if got := host.removed; len(got) != 2 || got[0] != "todo-b" || got[1] != "todo-a" {
		t.Fatalf("remove order = %v, want todo-b,todo-a", got)
	}
}

func TestReceivesPRCI(t *testing.T) {
	prURL := "https://github.com/example/repo/pull/1"
	tests := []struct {
		name string
		todo todobook.Todo
		want bool
	}{
		{name: "done task", todo: todobook.Todo{DoneAt: ptrTime(time.Now())}, want: false},
		{name: "start error", todo: todobook.Todo{StartError: "boom", Origin: "main"}, want: false},
		{name: "reviewing", todo: todobook.Todo{Phase: assistantwire.TaskPhaseReviewing, Origin: "main"}, want: false},
		{name: "owner wait", todo: todobook.Todo{
			Origin: "main", PRURL: prURL,
			WaitState: &assistantwire.TaskWaitState{WaitingOn: "user"},
		}, want: false},
		{name: "external parked autonomous task", todo: todobook.Todo{
			Origin: "main", PRURL: prURL, WaitingKind: "external",
			WaitState: &assistantwire.TaskWaitState{WaitingOn: "external"},
		}, want: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ReceivesPRCI(tc.todo, prURL, true, true, false); got != tc.want {
				t.Fatalf("ReceivesPRCI=%v, want %v", got, tc.want)
			}
		})
	}
}

func TestIndexCandidatesFromRepositoryLink(t *testing.T) {
	now := time.Now()
	const url = "https://github.com/example/repo/pull/77"
	idx := NewIndex()
	todo := todobook.Todo{ID: "task-1", PRURL: url, Title: "Ship change", Origin: "main"}
	idx.AddTask(todo, []repository.TaskRepository{{Links: []repository.TaskLink{{
		Kind: "pull_request", Number: "77", CanonicalURL: url,
	}}}}, nil)
	item := &record.InboxItem{
		ID: "github:pr77", Source: "github", Kind: "mention", Last: "c1", UpdatedAt: now,
		Connector: &assistantwire.InboxConnector{URL: url},
	}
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

func ptrTime(v time.Time) *time.Time { return &v }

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
			bridge := New(nil, nil, NewLinker(items, nil), nil, nil, nil, host)
			items.Publish("i1", &record.InboxItem{ID: "i1", Source: "larkcli", Last: "c1",
				Connector: &assistantwire.InboxConnector{OwnerPromise: &connectorwire.OwnerPromise{RequestID: "asked"}}})
			answered, note := refTo(bridge, "i1"), "note"
			meanwhile(items)
			if _, err := bridge.ConfirmTodo(t.Context(), answered, "title", "", db.PersonalTodoFieldsEdit{}, &note, time.Now()); err != nil {
				t.Fatal(err)
			}
			if want := []string{"larkcli|i1|note|c1|asked"}; !slices.Equal(host.createdFrom, want) {
				t.Fatalf("made from %v, want the answered item %v", host.createdFrom, want)
			}
		})
	}
}

func TestConfirmTodoClipsTitleAndMapsLoadFailure(t *testing.T) {
	bridge, host := newTestBridge(t, "i1")
	host.changed = []string{"i1"}
	long := strings.Repeat("x", 250)
	item, err := bridge.ConfirmTodo(context.Background(), refTo(bridge, "i1"), long, "", db.PersonalTodoFieldsEdit{}, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if item.ID != "i1" {
		t.Fatalf("item=%q", item.ID)
	}
	if len([]rune(host.createTitle)) != TodoTitleMax {
		t.Fatalf("title length = %d, want %d", len([]rune(host.createTitle)), TodoTitleMax)
	}

	host.createErr = ErrTodosUnavailable
	_, err = bridge.ConfirmTodo(context.Background(), refTo(bridge, "i1"), "title", "", db.PersonalTodoFieldsEdit{}, nil, time.Now())
	if !errors.Is(err, ErrTodosUnavailable) {
		t.Fatalf("err=%v, want ErrTodosUnavailable", err)
	}
}

func TestRaiseEventFailureRetiresReadOnlyAndWakesBlocking(t *testing.T) {
	const url = "https://github.com/example/repo/pull/1"
	book := todobook.New(todobook.NewConfig(todobook.WithConfigNow(time.Now)))
	if _, err := book.LoadInventory(context.Background(), todobook.NewInventoryDeps()); err != nil {
		t.Fatal(err)
	}
	book.AddRow(context.Background(), db.TodoRow{ID: "t1", InboxItem: "i1"})
	ledgerBook := ledger.New(reachCore{}, nil, nil, nil, nil, nil, nil)
	ledgerBook.Publish("i1", &record.InboxItem{ID: "i1", Source: "github", Kind: "mention", Last: "c1", UpdatedAt: time.Now()})
	host := &fakeBridgeHost{}
	events := &fakeEventRemover{}
	bridge := New(book, nil, NewLinker(ledgerBook, nil), nil, nil, events, host)
	event := turns.TaskInboxEvent{ID: "e1", Todo: "t1", Inbox: prompts.SuperviseInbox{Item: "i1", URL: url, PRs: []string{url}}}

	bridge.RaiseEventFailure(context.Background(), event)
	if got := events.removed; len(got) != 1 || got[0] != "e1" {
		t.Fatalf("removed events=%v, want e1", got)
	}
	if len(host.wakes) != 0 {
		t.Fatalf("read-only PR event woke supervisor: %v", host.wakes)
	}

	event.Inbox.URL = url
	ledgerBook.Publish("i1", &record.InboxItem{ID: "i1", Source: "github", Kind: "review_conflict", Last: "c2", UpdatedAt: time.Now()})
	bridge.RaiseEventFailure(context.Background(), event)
	if !slices.Equal(host.wakes, []WakeKind{WakeSupervisor()}) {
		t.Fatalf("blocking event wakes=%v, want one supervision wake", host.wakes)
	}
}

type fakeEventRemover struct{ removed []string }

func (f *fakeEventRemover) RemoveInboxEvent(_ context.Context, id string) (bool, error) {
	f.removed = append(f.removed, id)
	return true, nil
}

const deliverURL = "https://github.com/example/repo/pull/7"

func parkedTask() todobook.Todo {
	return todobook.Todo{ID: "t1", Supervision: &todobook.Supervision{State: todobook.ReviewParked, Reviews: []todobook.TaskReview{{Verdict: todobook.ReviewParked}}}}
}

func deliverTo(t *testing.T, host *fakeBridgeHost, it *record.InboxItem, task todobook.Todo, pending *ForwardRecord) Delivery {
	t.Helper()
	bridge := New(nil, &bridgeStore{}, nil, &ForwardLedger{}, nil, nil, host)
	return bridge.Deliver(t.Context(), it, task, deliverURL, "envelope", pending, true)
}

func wantCalls(t *testing.T, host *fakeBridgeHost, want ...string) {
	t.Helper()
	if !slices.Equal(host.calls, want) {
		t.Fatalf("calls = %v, want %v", host.calls, want)
	}
}

// Every skipped deployment is checked for staleness once. Only the first attempt at an unmuted one may reach the
// deployment wait.
func TestDeliverDeploymentSkipStaleness(t *testing.T) {
	waiting := NewDelivery(StatusQueued, "mac", "worker", "wait-1", "", true, false, false, false)
	pending := &ForwardRecord{Status: StatusFallback, MachineID: "mac", SessionID: "main", ClientMsgID: "first", Reason: todobook.ReviewParked}
	for _, tc := range []struct {
		name         string
		muted, stale bool
		pending      *ForwardRecord
		waiting      *Delivery
		status       string
		want         []string
	}{
		{name: "first attempt joins the wait", waiting: &waiting, status: StatusQueued, want: []string{"stale:deployment"}},
		{name: "first attempt outside the wait", status: StatusFallback,
			want: []string{"stale:deployment", "relay:peek", "supervisor", "budget", "relay:announce"}},
		{name: "first attempt is stale", stale: true, want: []string{"stale:deployment"}},
		{name: "retry never joins the wait", pending: pending, waiting: &waiting, status: StatusFallback,
			want: []string{"stale:read", "supervisor", "budget", "relay:direct"}},
		{name: "stale retry", pending: pending, waiting: &waiting, stale: true, want: []string{"stale:read"}},
		{name: "muted never joins the wait", muted: true, waiting: &waiting, status: StatusFallback,
			want: []string{"stale:read", "relay:peek", "supervisor", "budget", "relay:announce"}},
		{name: "stale muted wakes nobody", muted: true, waiting: &waiting, stale: true, want: []string{"stale:read"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := &fakeBridgeHost{machine: "mac", conv: "main", stale: tc.stale, waiting: tc.waiting}
			it := &record.InboxItem{ID: "i1", Source: source.PostSource, Kind: inboxcontext.DeploymentSkipKind, Last: "c1"}
			if tc.muted {
				it.Done(time.Now(), "read")
				it.Chain = []record.InboxChainEntry{{Kind: record.ChainDone, By: ledger.DoneByMuted}}
				if it.NowKey() != record.NowDoneMuted {
					t.Fatalf("item state = %q, want muted", it.NowKey())
				}
			}
			if got := deliverTo(t, host, it, parkedTask(), tc.pending); got.Status() != tc.status {
				t.Fatalf("delivery = %+v, want status %q", got, tc.status)
			}
			wantCalls(t, host, tc.want...)
		})
	}
}

func TestDeliverParkedNotice(t *testing.T) {
	it := &record.InboxItem{ID: "i1", Source: "github", Kind: "review_conflict", Last: "c1"}

	t.Run("an announced change settles before any supervisor lookup", func(t *testing.T) {
		host := &fakeBridgeHost{announced: true}
		if got := deliverTo(t, host, it, parkedTask(), nil); !got.Coalesced() || !got.CommitLedger() || got.Status() != StatusFallback {
			t.Fatalf("delivery = %+v, want the event settled by the announcement", got)
		}
		wantCalls(t, host, "relay:peek")
	})
	t.Run("a retry keeps its first id outside the window", func(t *testing.T) {
		host := &fakeBridgeHost{machine: "mac", conv: "main", announced: true}
		pending := &ForwardRecord{Status: StatusFallback, MachineID: "mac", SessionID: "main", ClientMsgID: "first", Reason: todobook.ReviewParked}
		if got := deliverTo(t, host, it, parkedTask(), pending); got.Coalesced() || got.Status() != StatusFallback || got.SessionID() != "main" {
			t.Fatalf("delivery = %+v, want the retry sent", got)
		}
		wantCalls(t, host, "supervisor", "budget", "relay:direct")
		if host.onceID != "first" {
			t.Fatalf("retry used id %q, want the first one", host.onceID)
		}
	})
}

// The resume takes the to-do and the computer as read before it; the target is checked again only inside the resume.
func TestDeliverResumesFromTheSnapshot(t *testing.T) {
	task := todobook.Todo{ID: "t1", Title: "as read", Agents: []todobook.TodoAgent{{MachineID: "mac", SessionID: "worker"}}}
	pending := &ForwardRecord{Status: statusUncertain, MachineID: "mac", SessionID: "worker", ClientMsgID: "first", WasResume: true, ForwardedAt: time.Now()}
	host := &fakeBridgeHost{
		bound:  &proto.Session{MachineID: "mac", SessionID: "worker", Status: proto.StatusOffline},
		device: assistantwire.Device{ID: "mac", Name: "Studio", Reachable: true},
	}
	got := deliverTo(t, host, &record.InboxItem{ID: "i1", Source: "github", Kind: "mention", Last: "c1"}, task, pending)
	if got.Status() != StatusResumed || got.ClientMsgID() != "first" {
		t.Fatalf("delivery = %+v, want a resume under the first id", got)
	}
	wantCalls(t, host, "bound", "budget", "resume")
	if host.resumed.Title != "as read" || host.resumedOn.Name != "Studio" {
		t.Fatalf("resumed %+v on %+v, want the caller's snapshot", host.resumed, host.resumedOn)
	}
}

func TestOwnerBotHandoffEligibility(t *testing.T) {
	tests := []struct {
		name, source, kind string
		want               bool
	}{
		{"owner request", "larkcli", "bot_handoff", false},
		{"ordinary human chat", "larkcli", "dm", true},
		{"legacy human chat", "larkcli", "bot", true},
		{"another connector's kind", "example", "bot_handoff", true},
		{"another connector's copy of a Lark chat", "example", "bot", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			trusted := tc.source == "larkcli"
			it := &record.InboxItem{
				Source: tc.source, Kind: tc.kind, SourceTrusted: &trusted,
				Connector: &assistantwire.InboxConnector{Thread: "larkcli:chat:example", Tags: []connector.Tag{{Key: "sender", Value: "ou_example"}}},
			}
			if got := it.TaskLinkEligible(); got != tc.want {
				t.Fatalf("eligibility=%v, want %v", got, tc.want)
			}
		})
	}
}
