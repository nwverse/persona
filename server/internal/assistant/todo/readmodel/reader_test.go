package readmodel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/orphans"
	"github.com/nwverse/persona/server/internal/assistant/task/revision"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todo/timeline/timelinewire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

var readNow = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

// fakeHost answers a read from fixed facts. touch runs at every question: a test checks there what the reader may not
// hold while it asks.
type fakeHost struct {
	mu      sync.Mutex
	asked   map[string]int
	touch   func()
	asks    map[string]TodoAsk
	plans   map[string]*Plan
	planErr error
	runs    RunInputs
	repos   map[string][]repository.TaskRepository
	after   map[string][]string
}

func (h *fakeHost) ask(what string) {
	h.mu.Lock()
	if h.asked == nil {
		h.asked = map[string]int{}
	}
	h.asked[what]++
	h.mu.Unlock()
	if h.touch != nil {
		h.touch()
	}
}

func (h *fakeHost) EnsureLoaded(context.Context) error { h.ask("loaded"); return nil }
func (h *fakeHost) FormatOwned(t todobook.Todo) todobook.Todo {
	return t
}
func (h *fakeHost) Asks(context.Context, *time.Location, map[string]bool) map[string]TodoAsk {
	h.ask("asks")
	return h.asks
}
func (h *fakeHost) DecisionReviews(context.Context, []ListedTodo) error { h.ask("reviews"); return nil }
func (h *fakeHost) Briefs(_ context.Context, rows []ListedTodo, _ map[string]todobook.Todo, _ map[string]bool) error {
	h.ask("briefs")
	for i := range rows {
		rows[i].Brief = &briefs.TaskBrief{Goal: "goal of " + rows[i].ID}
	}
	return nil
}
func (h *fakeHost) ResultReport(context.Context, todobook.Todo) *assistantwire.TaskResultReport {
	h.ask("report")
	return nil
}
func (h *fakeHost) IsLeader(context.Context, string) bool { h.ask("leader"); return false }
func (h *fakeHost) Plans(_ context.Context, ids []string) (map[string]*Plan, error) {
	h.ask("plans:" + strings.Join(ids, ","))
	return h.plans, h.planErr
}
func (h *fakeHost) Queued(context.Context, todobook.Todo, bool, []string, string) (*PlanItem, error) {
	h.ask("queued")
	return nil, nil
}
func (h *fakeHost) RequestBlockers(_ context.Context, _, _ string, after []string, _ taskapp.SavedPrerequisites) []string {
	h.ask("request blockers")
	return after
}
func (h *fakeHost) Accepted(context.Context, todobook.Todo, string) bool {
	h.ask("accepted")
	return true
}
func (h *fakeHost) FallbackAfter(_ context.Context, t todobook.Todo, _ string, _ []string) ([]string, error) {
	h.ask("fallback")
	return h.after[t.ID], nil
}
func (h *fakeHost) Repositories(context.Context, []string) (map[string][]repository.TaskRepository, error) {
	h.ask("repositories")
	return h.repos, nil
}
func (h *fakeHost) RunInputs(context.Context, map[string]map[string]bool) RunInputs {
	h.ask("runs")
	return h.runs
}
func (h *fakeHost) RuntimeFacts(_ context.Context, rows []ListedTodo) []RuntimeFact {
	h.ask("runtime")
	out := make([]RuntimeFact, len(rows))
	for i := range rows {
		out[i].Agents = slices.Clone(rows[i].Agents)
	}
	return out
}
func (h *fakeHost) Pipelines(context.Context, []ListedTodo, []projection.Facts, RunInputs, map[string][2]string, time.Time) error {
	h.ask("pipelines")
	return nil
}
func (h *fakeHost) Shown(_ context.Context, ids []string) map[string]bool {
	h.ask("shown")
	return map[string]bool{}
}
func (h *fakeHost) Logf(string, ...any) { h.ask("log") }

// quietTimers is an assistant that stopped: the view book arms nothing.
type quietTimers struct{}

func (quietTimers) ViewActive() bool                                 { return false }
func (quietTimers) ViewRunning() bool                                { return false }
func (quietTimers) ViewLoaded() bool                                 { return true }
func (quietTimers) ViewSettle()                                      {}
func (quietTimers) ViewWake(uint64)                                  {}
func (quietTimers) ViewRecheckBatch(map[string]bool, uint64, uint64) {}

// edgeStore answers the stored blocker edges.
type edgeStore struct {
	rows []db.TodoBlockerRow
	err  error
}

func (e edgeStore) ListTodoReadinessBlockers(context.Context, []string) ([]db.TodoBlockerRow, error) {
	return e.rows, e.err
}

type readerEnv struct {
	*Reader
	book   *todobook.Book
	views  *revision.View
	writes *revision.Book
	host   *fakeHost
}

func newReaderEnv(t *testing.T, blockers blockerReader, rows ...db.TodoRow) readerEnv {
	t.Helper()
	e := readerEnv{book: todobook.New(todobook.Config{}), views: &revision.View{}, writes: &revision.Book{}, host: &fakeHost{}}
	if _, err := e.book.LoadInventory(t.Context(), todobook.InventoryDeps{}); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		e.add(row)
	}
	e.Reader = New(e.book, e.views, e.writes, briefs.New(), &orphans.Book{}, nil, nil, blockers, e.host)
	return e
}

func (e readerEnv) add(row db.TodoRow) {
	if row.CreatedAt.IsZero() {
		row.CreatedAt = readNow.Add(-time.Hour)
	}
	row.UpdatedAt = row.CreatedAt
	if row.Title == "" {
		row.Title = row.ID
	}
	e.book.AddRow(context.Background(), row)
	e.writes.Changed()
}

var readRequest = Request{Prefs: Prefs{V2: true, FoldChildren: true, PendingReview: 48, CanWait: 24}, Zone: time.UTC}

func (e readerEnv) read(t testing.TB, briefs bool) ([]ListedTodo, TodoProjection) {
	t.Helper()
	rows, err := e.Collect(context.Background(), briefs, true, nil, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	p := e.Project(context.Background(), rows, readNow, readRequest, nil, false, true)
	if p.Err != nil {
		t.Fatal(p.Err)
	}
	p.Apply(rows)
	return rows, p
}

func idsOf(rows []ListedTodo) string { return strings.Join(rowIDs(rows), " ") }

func TestCollectListsNewestFirstAndEqualTimesByID(t *testing.T) {
	e := newReaderEnv(t, nil, db.TodoRow{ID: "b"}, db.TodoRow{ID: "a"}, db.TodoRow{ID: "new", CreatedAt: readNow}, db.TodoRow{ID: "old", CreatedAt: readNow.Add(-48 * time.Hour)})
	rows, p := e.read(t, true)
	if got := idsOf(rows); got != "new a b old" {
		t.Fatalf("order = %s", got)
	}
	for i := range rows {
		if rows[i].View != &p.Views[i] || rows[i].TaskSummary != &p.Tasks[i].Summary || rows[i].Brief == nil {
			t.Fatalf("row %s is not the projection's row %d", rows[i].ID, i)
		}
	}
	if e.host.asked["briefs"] != 1 || e.host.asked["asks"] != 1 || e.host.asked["repositories"] != 1 || e.host.asked["runs"] != 1 {
		t.Fatalf("a list read asked %v, want one batch of each", e.host.asked)
	}
}

// The plans of a request's pieces are read in one batch, and a piece the owner started waits for its plan task's own
// prerequisites. A plan that cannot be read fails the list; one that does not exist does not.
func TestGatedPiecesReadTheirPlansInOneBatch(t *testing.T) {
	e := newReaderEnv(t, nil, db.TodoRow{ID: "root", RequireAcceptedAfter: true},
		db.TodoRow{ID: "one", PartOf: "root", PlanID: "plan"}, db.TodoRow{ID: "two", PartOf: "root", PlanID: "plan"},
		db.TodoRow{ID: "lost", PartOf: "root", PlanID: "gone"})
	e.host.plans = map[string]*Plan{"plan": NewPlan(true, []PlanItem{
		NewPlanItem("one", "root", []string{"two"}).StartedByOwner(true).DueByEstimate(true), NewPlanItem("two", "root", []string{"one"}),
	})}
	rows, err := e.Collect(t.Context(), false, false, nil, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	batches := 0
	for what, n := range e.host.asked {
		if strings.HasPrefix(what, "plans:") {
			batches += n
		}
	}
	if batches != 1 {
		t.Fatalf("asked %v, want one batch of plans", e.host.asked)
	}
	byID := map[string]*ListedTodo{}
	for i := range rows {
		byID[rows[i].ID] = &rows[i]
	}
	if got := byID["one"]; !slices.Equal(got.PrerequisiteBlockers, []string{"two"}) || !got.DueFromEstimate() {
		t.Fatalf("the started piece waits for %v, due from the estimate %v", got.PrerequisiteBlockers, got.DueFromEstimate())
	}
	for _, id := range []string{"two", "lost"} {
		if got := byID[id]; got.PrerequisiteBlockers == nil || len(got.PrerequisiteBlockers) != 0 || got.DueFromEstimate() {
			t.Fatalf("%s waits for %v, want an empty list that says it passed the gate", id, got.PrerequisiteBlockers)
		}
	}
	if byID["root"].PrerequisiteBlockers != nil {
		t.Fatal("the request itself is no gated piece")
	}
	e.host.planErr = errors.New("store down")
	if _, err := e.Collect(t.Context(), false, false, nil, time.UTC); !errors.Is(err, e.host.planErr) {
		t.Fatalf("a failed plan read answered %v", err)
	}
}

// Stored edges are the truth where the store keeps them. When they cannot be read, the open rows still show, as
// checking, and the read says it may not replace a complete snapshot; a closed row is left alone.
func TestUnreadableBlockersDegradeTheRead(t *testing.T) {
	done := readNow.Add(-time.Minute)
	e := newReaderEnv(t, edgeStore{err: errors.New("store down")}, db.TodoRow{ID: "open"}, db.TodoRow{ID: "closed", DoneAt: &done})
	rows, p := e.read(t, false)
	if p.Err != nil || p.TaskListErr == nil {
		t.Fatalf("err %v, task list err %v", p.Err, p.TaskListErr)
	}
	for _, row := range rows {
		if row.BlockerReadFailed != (row.ID == "open") {
			t.Fatalf("%s: read failed = %v", row.ID, row.BlockerReadFailed)
		}
	}

	e = newReaderEnv(t, edgeStore{rows: []db.TodoBlockerRow{{ID: "edge", TodoID: "open", Kind: "todo_done", TargetRef: "base", State: "active"}}},
		db.TodoRow{ID: "open", After: []string{"stale"}}, db.TodoRow{ID: "base", Title: "Lay the base"})
	rows, p = e.read(t, false)
	i := slices.IndexFunc(rows, func(row ListedTodo) bool { return row.ID == "open" })
	if row := rows[i]; p.TaskListErr != nil || !slices.Equal(row.After, []string{"base"}) || len(row.ActiveBlockers) != 1 || row.ActiveBlockers[0].TargetTitle != "Lay the base" {
		t.Fatalf("after %v, blockers %+v, err %v", row.After, row.ActiveBlockers, p.TaskListErr)
	}
	if e.host.asked["fallback"] != 0 {
		t.Fatal("the to-dos' own lists were read beside the stored edges")
	}
}

// Without stored edges each open row's own prerequisites hold it back.
func TestFallbackReadinessNamesItsTargets(t *testing.T) {
	e := newReaderEnv(t, nil, db.TodoRow{ID: "base", Title: "Lay the base"}, db.TodoRow{ID: "next", After: []string{"base"}})
	e.host.after = map[string][]string{"next": {"base"}}
	rows, _ := e.read(t, false)
	i := slices.IndexFunc(rows, func(row ListedTodo) bool { return row.ID == "next" })
	if row := rows[i]; row.Wait == nil || row.View.Section != assistantwire.TodoListSectionWaiting || len(row.Prerequisites) != 1 || row.Prerequisites[0].Title != "Lay the base" {
		t.Fatalf("view %+v, wait %+v, prerequisites %+v", row.View, row.Wait, row.Prerequisites)
	}
	if n := e.host.asked["shown"]; n != 0 {
		t.Fatalf("an owner's read asked %d times what an extension is shown", n)
	}
	req := readRequest
	req.Extension = true
	named := e.ResolveBlockers(t.Context(), targets{"base": {}}, req)
	if named["base"].Title == "Lay the base" {
		t.Fatal("an extension was told the title of a to-do it is not shown")
	}
}

// No question is asked with the to-do book's or the view book's lock held: the host takes both at every one of them,
// as the assistant's own answers do.
func TestNoLockIsHeldWhileTheHostAnswers(t *testing.T) {
	e := newReaderEnv(t, edgeStore{}, db.TodoRow{ID: "root", RequireAcceptedAfter: true}, db.TodoRow{ID: "piece", PartOf: "root", PlanID: "plan"})
	e.host.asks = map[string]TodoAsk{"root": {TodoDecisionAsk: assistantwire.TodoDecisionAsk{AskedAt: readNow}}}
	e.host.touch = func() {
		e.book.AddRow(context.Background(), db.TodoRow{ID: "probe", Title: "probe", CreatedAt: readNow, UpdatedAt: readNow})
		e.views.Moves()
		e.writes.Changed()
	}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		rows, p := e.read(t, true)
		e.ListSeen(quietTimers{}, e.views.Gen(), e.writes.Writes(), e.views.Moves(), p)
		_, _ = e.BoardCounts(context.Background(), readNow, readRequest)
		_ = PageOf(rows, p, nil, 10, nil, FieldsList)
	}()
	select {
	case <-finished:
	case <-time.After(30 * time.Second):
		t.Fatal("a question was asked with a lock held")
	}
}

// A read that began before a write names no revision and replaces nothing that was told since.
func TestALateReadNamesNoRevision(t *testing.T) {
	e := newReaderEnv(t, nil, db.TodoRow{ID: "first"})
	labels := map[string]string{"conv": "Release"}
	rev, gen, moves := e.writes.ListRevision(), e.views.Gen(), e.views.Moves()
	_, p := e.read(t, false)
	e.ListSeen(quietTimers{}, gen, rev.Rows(), moves, p)
	tag, ok := e.RevisionOf(rev, p, readRequest.Prefs, labels)
	if !ok || tag != e.CurrentRevision(readRequest.Prefs, labels) || !strings.HasPrefix(tag, `W/"tr1-`) {
		t.Fatalf("a read nothing interrupted: %q, %v; current %q", tag, ok, e.CurrentRevision(readRequest.Prefs, labels))
	}
	if !RevisionMatches([]string{`"x", ` + tag}, tag) || !RevisionMatches([]string{"*"}, tag) || RevisionMatches([]string{`"x"`}, tag) {
		t.Fatal("If-None-Match is misread")
	}
	other := readRequest.Prefs
	other.CanWait++
	if e.CurrentRevision(other, labels) == tag || e.CurrentRevision(readRequest.Prefs, map[string]string{"conv": "Launch"}) == tag {
		t.Fatal("a setting or a direction's name left the revision as it was")
	}

	e.add(db.TodoRow{ID: "second"})
	if late, ok := e.RevisionOf(rev, p, readRequest.Prefs, labels); ok || late != "" {
		t.Fatalf("the late read was named %q", late)
	}
	if e.CurrentRevision(readRequest.Prefs, labels) == tag {
		t.Fatal("a write left the revision as it was")
	}
	if e.ViewsSeen(quietTimers{}, gen, rev.Rows(), p, nil) {
		t.Fatal("the late read was told as news")
	}
}

// Reads share what the host keeps (a cached plan, an ask, a computer's sessions) and the book's rows: none of them
// writes to it. Run with -race.
func TestConcurrentReadsShareTheirSources(t *testing.T) {
	var rows []db.TodoRow
	for i := range 12 {
		rows = append(rows, db.TodoRow{ID: fmt.Sprintf("piece%d", i), PartOf: "root", PlanID: "plan", After: []string{"root"}})
	}
	rows = append(rows, db.TodoRow{ID: "root", RequireAcceptedAfter: true})
	e := newReaderEnv(t, edgeStore{rows: []db.TodoBlockerRow{{ID: "edge", TodoID: "piece1", Kind: "todo_done", TargetRef: "root", State: "active"}}}, rows...)
	items := make([]PlanItem, 12)
	for i := range items {
		items[i] = NewPlanItem(fmt.Sprintf("piece%d", i), "root", []string{"root"}).StartedByOwner(true)
	}
	e.host.plans = map[string]*Plan{"plan": NewPlan(true, items)}
	e.host.asks = map[string]TodoAsk{"piece2": {TodoDecisionAsk: assistantwire.TodoDecisionAsk{AskedAt: readNow, Outcome: "decide", Verdict: "Pick one"}}}
	e.host.runs = RunInputs{Sessions: map[[2]string]proto.Session{}, Failed: map[string]bool{}}
	want, _ := e.read(t, true)
	wantJSON, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 5 {
				list, p := e.read(t, true)
				got, err := json.Marshal(list)
				if err != nil || !bytes.Equal(got, wantJSON) {
					t.Errorf("a concurrent read differs: %v", err)
				}
				e.ListSeen(quietTimers{}, e.views.Gen(), e.writes.Writes(), e.views.Moves(), p)
				e.RevisionOf(e.writes.ListRevision(), p, readRequest.Prefs, nil)
				_ = PageOf(list, p, nil, 5, nil, FieldsNotes)
			}
		})
	}
	wg.Go(func() {
		for range 50 {
			e.writes.Changed()
			e.views.Views()
		}
	})
	wg.Wait()
}

// The settings are hashed into every client's kept revision: another spelling would answer each of them in full once
// more after an upgrade.
func TestPrefsKeepTheirFingerprint(t *testing.T) {
	p := Prefs{V2: true, FoldChildren: true, PendingReview: 48, CanWait: 24, Timezone: "UTC", AutoSeen: "all_autonomous", QuietHours: "22:00-08:00", DigestMinutes: 30, RestartResume: true, RuleSuggestions: true}
	raw, err := json.Marshal(p)
	const want = `{"V2":true,"FoldChildren":true,"PendingReview":48,"CanWait":24,"Timezone":"UTC","AutoSeen":"all_autonomous","QuietHours":"22:00-08:00","DigestMinutes":30,"RestartResume":true,"PrioritizeOwnerRequests":false,"RuleSuggestions":true}`
	if err != nil || string(raw) != want {
		t.Fatalf("prefs = %s (%v)\nwant    %s", raw, err, want)
	}
	if got := p.Metadata(); len(got.SettingsRevision) != 32 || got.SettingsRevision == (Prefs{}).Metadata().SettingsRevision {
		t.Fatalf("settings revision %q", got.SettingsRevision)
	}
}

func TestListRepresentations(t *testing.T) {
	notes := "\n  First line  \nsecond"
	l := List{Todos: []ListedTodo{{Todo: todobook.Todo{ID: "t", Title: "T", Notes: notes, Brief: &briefs.TaskBrief{Goal: "G"}}}}, TodoWriteSeq: 7}
	fields := func(as string) (map[string]any, map[string]any) {
		raw, err := json.Marshal(l.As(as))
		if err != nil {
			t.Fatal(err)
		}
		var answer map[string]any
		if err := json.Unmarshal(raw, &answer); err != nil {
			t.Fatal(err)
		}
		return answer, answer["todos"].([]any)[0].(map[string]any)
	}
	full, row := fields(FieldsFull)
	if row["notes"] != notes || row["brief"].(map[string]any)["goal"] != "G" || full["todo_write_seq"] != 7.0 {
		t.Fatalf("full row %v", row)
	}
	short, row := fields(FieldsList)
	if _, has := row["notes"]; has || row["notes_preview"] != "First line" || row["brief"].(map[string]any)["goal"] != nil || short["todo_write_seq"] != 7.0 {
		t.Fatalf("list row %v", row)
	}
	if _, row = fields(FieldsNotes); len(row) != 2 || row["id"] != "t" || row["notes"] != notes {
		t.Fatalf("notes row %v", row)
	}
}

func TestBoundedAndPageContinueFromTheLastRow(t *testing.T) {
	done := readNow
	rows := make([]ListedTodo, 6)
	for i := range rows {
		rows[i].Todo = todobook.Todo{ID: fmt.Sprintf("t%d", i), CreatedAt: readNow.Add(-time.Duration(i) * time.Hour)}
		if i%2 == 1 {
			rows[i].DoneAt = &done
		}
	}
	kept, next, more := Bounded(rows, 1)
	if idsOf(kept) != "t0 t1 t2 t4" || next == "" || !more {
		t.Fatalf("bounded: %s, %q, %v", idsOf(kept), next, more)
	}
	first := PageOf(rows, TodoProjection{}, nil, 4, nil, FieldsFull)
	if len(first.Todos) != 4 || !first.HasMore || first.NextCursor != cursorAfter(&rows[3]) || first.Oversized {
		t.Fatalf("page: %d rows, %+v", len(first.Todos), first.TodoPageMetadata)
	}
	rows[0].Title = strings.Repeat("x", pageBudgetBytes+1)
	if big := PageOf(rows, TodoProjection{}, nil, 4, nil, FieldsFull); len(big.Todos) != 1 || !big.Oversized || !big.HasMore {
		t.Fatalf("one row over the budget: %d rows, %+v", len(big.Todos), big.TodoPageMetadata)
	}
}

func TestRepoGateWithoutADeliveryPRNamesNoBlocker(t *testing.T) {
	var bound repository.TaskRepository
	bound.RepoID = "example/app"
	gate := RepoGate(todobook.Todo{ID: "t"}, []repository.TaskRepository{bound})
	if gate == nil || gate.State != assistantwire.TodoRepoGateStateMissingPr || gate.BlockingRepo != "" || gate.TargetCount != 1 {
		t.Fatalf("gate = %+v", gate)
	}
	if done := readNow; RepoGate(todobook.Todo{ID: "t", DoneAt: &done}, []repository.TaskRepository{bound}) != nil {
		t.Fatal("a closed to-do keeps a live gate")
	}
}

func TestTimelineFeed(t *testing.T) {
	if all, ext := TimelineKinds(false), TimelineKinds(true); !slices.Contains(all, timelinewire.FeedAnswered) || slices.Contains(ext, timelinewire.FeedAnswered) || len(ext) != len(all)-1 {
		t.Fatalf("kinds %v, to an extension %v", all, ext)
	}
	feed := TimelineFeed([]assistantwire.FeedItem{{ID: "n", Kind: assistantwire.FeedNotice}, {ID: "r", Kind: timelinewire.FeedReceipt, Body: json.RawMessage(`{"state":"done"}`)}})
	if len(feed) != 1 || feed[0].ID != "r" || !NamesItsMachines(feed) {
		t.Fatalf("feed %+v", feed)
	}
	feed[0].Body = json.RawMessage(`{"state":"done","machine_id":"m","session_id":"s"}`)
	if NamesItsMachines(feed) {
		t.Fatal("a receipt that names its run asks for no computer's name")
	}
	d := Timeline(timelinewire.Input{}, []db.TodoDecisionRow{{ID: "d", Question: "Which?", Choice: "A", CreatedAt: readNow}})
	if len(d.Rounds) != 1 || len(d.Rounds[0].Entries) != 1 || d.Rounds[0].Entries[0].Question != "Which?" || d.Rounds[0].Entries[0].Text != "A" {
		t.Fatalf("the stored decision is not in the rounds: %+v", d.Rounds)
	}
	full := make([]timelinewire.FeedItem, TimelineFeedCap)
	for i := range full {
		full[i] = timelinewire.FeedItem{ID: fmt.Sprint(i), At: readNow.Add(-time.Duration(i) * time.Minute), Kind: timelinewire.FeedReceipt, Body: json.RawMessage(`{"state":"done"}`)}
	}
	old := []db.TodoDecisionRow{{ID: "old", Question: "Long ago?", CreatedAt: readNow.Add(-1000 * time.Hour)}}
	holds := func(feed []timelinewire.FeedItem) bool {
		return slices.ContainsFunc(Timeline(timelinewire.Input{Feed: feed}, old).Rounds, func(round assistantwire.TodoRound) bool {
			return slices.ContainsFunc(round.Entries, func(e assistantwire.TodoTimelineEntry) bool { return e.Question == "Long ago?" })
		})
	}
	if holds(full) || !holds(full[:TimelineFeedCap-1]) {
		t.Fatal("only a feed at its cap leaves out what came before its newest items")
	}
}
