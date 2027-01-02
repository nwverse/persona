package workspace

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/todo/journey"
	"github.com/nwverse/persona/server/internal/assistant/todo/mergetrain"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

var errBookDown = errors.New("todos service unavailable")

// fakeTask is a to-do as the root's to-dos answer TraceTask and MergeTrainTask: its id and title, the DTO journey
// decodes (a map of the journey's fields), and the merge train entries of its open PRs. Entries keeps what it was
// handed, and leaves out the entries whose PR URL excluded holds.
type fakeTask struct {
	id, title string
	dto       any
	entries   []mergetrain.Entry
	excluded  *map[string]bool
}

func (t fakeTask) ID() string    { return t.id }
func (t fakeTask) Title() string { return t.title }
func (t fakeTask) DTO() any      { return t.dto }

func (t fakeTask) Entries(excluded map[string]bool) []mergetrain.Entry {
	if t.excluded != nil {
		*t.excluded = excluded
	}
	var out []mergetrain.Entry
	for _, e := range t.entries {
		if !excluded[e.PRURL] {
			out = append(out, e)
		}
	}
	return out
}

// newTask is a to-do with id and title whose DTO carries them, as the root's Todo does.
func newTask(id, title string) fakeTask {
	return fakeTask{id: id, title: title, dto: map[string]any{"id": id, "title": title, "created_at": time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}}
}

// fakeHost is the read views' Host in their tests: the platform's fake, the to-do book (tasks, by id) and what an
// extension may not see of it, each to-do's queue places, wait on the owner and neighbours, the merge train's
// to-dos, and what the views asked of it, in order.
type fakeHost struct {
	*platformtest.FakeBase
	loadErr       error
	inventoryErr  error
	tasks         map[string]fakeTask
	hidden        map[string]bool
	queue         map[string][]journey.QueueItem
	waitingSince  map[string]time.Time
	cannotWaiting map[string]bool
	askReadFailed bool
	lastTaskFull  bool
	lastAskFull   bool
	neighbors     map[string][]string
	now           time.Time
	trains        []MergeTrainTask
	mu            sync.Mutex
	asked         []string
	hiddenAsked   [][]string
}

func newHost(base *platformtest.FakeBase) *fakeHost {
	return &fakeHost{FakeBase: base, tasks: map[string]fakeTask{}, now: time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC)}
}

func newComponent(h *fakeHost, extra ...Option) *Component {
	opts := []Option{
		WithClock(func() time.Time { return h.now }),
		WithUnavailableErr(errBookDown),
		WithQueueReader(h.queueOf),
		WithRunSessions(h.runSessions),
		WithMergeTrainTasks(h.mergeTrainTasks),
	}
	opts = append(opts, extra...)
	return New(h, opts...)
}

func (h *fakeHost) note(what string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asked = append(h.asked, what)
}

func (h *fakeHost) askedOf() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.asked)
}

func (h *fakeHost) EnsureTodosLoaded(context.Context) error {
	h.note("load")
	return h.loadErr
}

func (h *fakeHost) LoadTodoInventory(context.Context) (bool, error) {
	h.note("inventory")
	return h.inventoryErr == nil, h.inventoryErr
}

func (h *fakeHost) TodosHidden(_ context.Context, ids []string, _ map[[2]string]proto.Session) map[string]bool {
	h.note("hidden")
	h.mu.Lock()
	h.hiddenAsked = append(h.hiddenAsked, slices.Clone(ids))
	h.mu.Unlock()
	out := map[string]bool{}
	for _, id := range ids {
		if h.hidden[id] {
			out[id] = true
		}
	}
	return out
}

func (h *fakeHost) TaskNow(_ context.Context, id string, full bool) (TraceTask, bool, error) {
	h.note("task " + id)
	h.lastTaskFull = full
	t, ok := h.tasks[id]
	if !ok {
		return nil, false, nil
	}
	return t, true, nil
}

func (h *fakeHost) queueOf(_ context.Context, id string) []journey.QueueItem {
	h.note("queue " + id)
	return h.queue[id]
}

func (h *fakeHost) runSessions(_ context.Context, machine string, _ map[string]bool) ([]proto.Session, error) {
	h.note("runs " + machine)
	return nil, nil
}

func (h *fakeHost) AskWaiting(_ context.Context, task TraceTask, full bool) (bool, time.Time, *assistantwire.TodoStoryPendingDecision, bool, bool) {
	h.note("ask " + task.ID())
	h.lastAskFull = full
	at, ok := h.waitingSince[task.ID()]
	return ok, at, nil, !h.askReadFailed, ok && h.cannotWaiting[task.ID()]
}

func (h *fakeHost) Neighbors(task TraceTask) []TraceTask {
	h.note("neighbors " + task.ID())
	var out []TraceTask
	for _, id := range h.neighbors[task.ID()] {
		out = append(out, h.tasks[id])
	}
	return out
}

func (h *fakeHost) mergeTrainTasks() []MergeTrainTask {
	h.note("trains")
	return h.trains
}

// traceStore is the store a trace reads besides the platform's: a to-do's blockers, restart checkpoint, recorded
// decisions, row, feed, and repository links, each counted when read.
type traceStore struct {
	*platformtest.MemStore
	blockers    map[string][]db.TodoBlockerRow
	blockersErr error
	recovery    db.TodoRecoveryState
	decisions   []db.TodoDecisionRow
	decisionErr error
	row         *db.TodoRow
	feed        []db.FeedRow
	feedErr     error
	repos       map[string][]repository.TaskRepository
	reposErr    error
	mu          sync.Mutex
	reads       []string
	repoBatchID [][]string
}

func (s *traceStore) FeedByRef(_ context.Context, ref string, _ []string, _ int) ([]db.FeedRow, error) {
	s.read("feed " + ref)
	return s.feed, s.feedErr
}

func (s *traceStore) read(what string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads = append(s.reads, what)
}

func (s *traceStore) ListTodoBlockersByTodo(_ context.Context, id string) ([]db.TodoBlockerRow, error) {
	s.read("blockers " + id)
	return s.blockers[id], s.blockersErr
}

func (s *traceStore) GetTodoRecoveryState(_ context.Context, id string) (db.TodoRecoveryState, bool, error) {
	s.read("recovery " + id)
	return s.recovery, s.recovery.TodoID == id, nil
}

func (s *traceStore) ListTodoDecisions(_ context.Context, id string, all bool) ([]db.TodoDecisionRow, error) {
	s.read("decisions " + id)
	if !all {
		return nil, errors.New("the trace reads every decision")
	}
	return s.decisions, s.decisionErr
}

func (s *traceStore) GetTodo(_ context.Context, id string) (*db.TodoRow, error) {
	s.read("row " + id)
	return s.row, nil
}

func (s *traceStore) ListTodoRepositories(_ context.Context, ids []string) (map[string][]repository.TaskRepository, error) {
	s.read("repos")
	s.mu.Lock()
	s.repoBatchID = append(s.repoBatchID, slices.Clone(ids))
	s.mu.Unlock()
	if s.reposErr != nil {
		return nil, s.reposErr
	}
	out := make(map[string][]repository.TaskRepository, len(ids))
	for _, id := range ids {
		if rows, ok := s.repos[id]; ok {
			out[id] = rows
		}
	}
	return out, nil
}

// singleRepoStore implements only single-todo TodoRepositories (without batch ListTodoRepositories).
type singleRepoStore struct {
	*platformtest.MemStore
	repos map[string]repository.TaskSet
	errs  map[string]error
	mu    sync.Mutex
	reads []string
}

func (s *singleRepoStore) TodoRepositories(_ context.Context, id string) (repository.TaskSet, error) {
	s.mu.Lock()
	s.reads = append(s.reads, id)
	s.mu.Unlock()
	if err := s.errs[id]; err != nil {
		return repository.TaskSet{}, err
	}
	return s.repos[id], nil
}
