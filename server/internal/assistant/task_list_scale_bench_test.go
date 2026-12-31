//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// scale2400Store simulates a production-scale manager database (~104 open + 2,308 closed todos)
// implementing WindowStore, TodoListSourceVersion, ListTodoStateChanges, ListTodoRepositories,
// and TodoRolePipelines while counting every store query for before/after comparison.
type scale2400Store struct {
	memStore
	todoStore
	mu           sync.RWMutex
	seq          atomic.Int64
	todos        map[string]db.TodoRow
	allIDs       []string
	coldIDs      []string
	residentIDs  []string
	agents       []db.TodoAgentRow
	repos        map[string][]repository.TaskRepository
	pipelines    map[string]*db.TodoRolePipelineRow
	states       map[string]db.TodoStateRow
	stateVer     map[string]string
	stages       map[string]json.RawMessage
	coldVerCalls atomic.Int64
	coldVerEpoch atomic.Int64
	onStagesRead func()
	queries      struct {
		version      atomic.Int64
		historyPage  atomic.Int64
		listTodos    atomic.Int64
		briefWindow  atomic.Int64
		stagesByID   atomic.Int64
		stateChanges atomic.Int64
		repos        atomic.Int64
		pipelines    atomic.Int64
	}
}

func newScale2400Store(openCount, closedCount int, now time.Time) *scale2400Store {
	st := &scale2400Store{
		todos:     make(map[string]db.TodoRow, openCount+closedCount),
		repos:     make(map[string][]repository.TaskRepository, openCount/2),
		pipelines: make(map[string]*db.TodoRolePipelineRow, 4),
		states:    make(map[string]db.TodoStateRow, openCount+closedCount),
		stateVer:  make(map[string]string, openCount+closedCount),
		stages:    make(map[string]json.RawMessage, openCount+closedCount),
	}
	st.seq.Store(100)
	oldDone := now.Add(-30 * 24 * time.Hour)
	for i := range openCount {
		id := fmt.Sprintf("todo_open_%04d", i)
		created := now.Add(-time.Duration(i+1) * time.Hour)
		row := db.TodoRow{
			ID:            id,
			Title:         fmt.Sprintf("Investigate steady-state task latency #%d", i),
			Notes:         "Detailed open task notes for projection benchmark.",
			Origin:        "conv_main",
			CreatedAt:     created,
			UpdatedAt:     created,
			StateRevision: 1,
		}
		execState := "idle"
		if i == 0 {
			execState = "running"
			st.agents = append(st.agents, db.TodoAgentRow{
				TodoID:    id,
				MachineID: "mac",
				SessionID: "run_linked",
				Title:     "Linked worker",
				LinkedAt:  created,
			})
		}
		st.todos[id] = row
		st.allIDs = append(st.allIDs, id)
		st.residentIDs = append(st.residentIDs, id)
		st.states[id] = db.TodoStateRow{
			State: db.TodoStateRecord{
				Lifecycle:      "open",
				ExecutionState: execState,
			},
		}
		st.stateVer[id] = "1"
		if i%3 == 0 {
			st.repos[id] = []repository.TaskRepository{{
				RepoID: "repo_persona",
				SourceSnapshot: repository.SourceSnapshot{
					Identity: repository.Identity{CanonicalURL: "https://github.com/nwverse/persona", Path: "nwverse/persona"},
				},
			}}
		}
	}
	for i := range closedCount {
		id := fmt.Sprintf("todo_closed_%04d", i)
		created := oldDone.Add(-time.Duration(i+1) * time.Hour)
		doneAt := created.Add(30 * time.Minute)
		row := db.TodoRow{
			ID:            id,
			Title:         fmt.Sprintf("Completed historical task item #%d (issue #%d)", i, 10000+i),
			Notes:         "Historical task notes.",
			Origin:        "conv_main",
			CreatedAt:     created,
			UpdatedAt:     doneAt,
			DoneAt:        &doneAt,
			StateRevision: 2,
			Terminal: &db.TodoTerminalHeader{
				Lifecycle:      "closed",
				CloseReason:    "user_done",
				ExecutionState: "idle",
			},
		}
		st.todos[id] = row
		st.allIDs = append(st.allIDs, id)
		st.coldIDs = append(st.coldIDs, id)
		st.states[id] = db.TodoStateRow{
			State: db.TodoStateRecord{
				Lifecycle:      "closed",
				CloseReason:    "user_done",
				ExecutionState: "idle",
			},
		}
		st.stateVer[id] = "2"
		st.stages[id] = json.RawMessage(`{"stage":"done"}`)
	}
	slices.Sort(st.coldIDs)
	slices.Sort(st.residentIDs)
	return st
}

func (s *scale2400Store) resetCounts() {
	s.queries.version.Store(0)
	s.queries.historyPage.Store(0)
	s.queries.listTodos.Store(0)
	s.queries.briefWindow.Store(0)
	s.queries.stagesByID.Store(0)
	s.queries.stateChanges.Store(0)
	s.queries.repos.Store(0)
	s.queries.pipelines.Store(0)
	s.coldVerCalls.Store(0)
}

func (s *scale2400Store) totalHeavyQueries() int64 {
	return s.queries.historyPage.Load() +
		s.queries.listTodos.Load() +
		s.queries.briefWindow.Load() +
		s.queries.stagesByID.Load() +
		s.queries.stateChanges.Load() +
		s.queries.repos.Load() +
		s.queries.pipelines.Load()
}

func (s *scale2400Store) TodoListSourceVersion(context.Context) (string, error) {
	s.queries.version.Add(1)
	return strconv.FormatInt(s.seq.Load(), 10), nil
}

func (s *scale2400Store) ColdHeaderVersion(_ context.Context, resident []string) (string, error) {
	s.coldVerCalls.Add(1)
	s.mu.RLock()
	defer s.mu.RUnlock()
	return fmt.Sprintf("cold:%d:%d:%d", len(s.coldIDs), len(resident), s.coldVerEpoch.Load()), nil
}

func (s *scale2400Store) ListTodos(ctx context.Context) ([]db.TodoRow, error) {
	s.queries.listTodos.Add(1)
	s.mu.RLock()
	defer s.mu.RUnlock()
	selected := db.SelectedTodoIDs(ctx)
	if selected != nil {
		out := make([]db.TodoRow, 0, len(selected))
		for _, id := range selected {
			if row, ok := s.todos[id]; ok {
				out = append(out, row)
			}
		}
		return out, nil
	}
	out := make([]db.TodoRow, 0, len(s.todos))
	for _, row := range s.todos {
		out = append(out, row)
	}
	return out, nil
}

func (s *scale2400Store) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) {
	return nil, nil
}
func (s *scale2400Store) ListAllTodoAgents(ctx context.Context) ([]db.TodoAgentRow, error) {
	selected := db.SelectedTodoIDs(ctx)
	if selected == nil {
		return slices.Clone(s.agents), nil
	}
	want := make(map[string]struct{}, len(selected))
	for _, id := range selected {
		want[id] = struct{}{}
	}
	var out []db.TodoAgentRow
	for _, a := range s.agents {
		if _, ok := want[a.TodoID]; ok {
			out = append(out, a)
		}
	}
	return out, nil
}
func (s *scale2400Store) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	return map[string]db.TodoThread{}, nil
}
func (s *scale2400Store) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	return map[string]db.TodoSource{}, nil
}
func (s *scale2400Store) ListTodoSupervision(context.Context) ([]db.TodoSupervisionRow, error) {
	return nil, nil
}

func (s *scale2400Store) ResidentTodoIDs(context.Context, time.Time) ([]string, error) {
	return slices.Clone(s.residentIDs), nil
}

func (s *scale2400Store) TodoGroup(_ context.Context, id string) ([]string, error) {
	return []string{id}, nil
}

func (s *scale2400Store) TodoHistoryPage(_ context.Context, after string, resident []string, limit int) ([]string, error) {
	s.queries.historyPage.Add(1)
	excluded := make(map[string]struct{}, len(resident))
	for _, id := range resident {
		excluded[id] = struct{}{}
	}
	start, found := slices.BinarySearch(s.coldIDs, after)
	if found {
		start++
	}
	out := make([]string, 0, min(limit, len(s.coldIDs)-start))
	for i := start; i < len(s.coldIDs) && len(out) < limit; i++ {
		id := s.coldIDs[i]
		if _, skip := excluded[id]; !skip {
			out = append(out, id)
		}
	}
	return out, nil
}

func (s *scale2400Store) ColdTodoCount(_ context.Context, resident []string) (int, error) {
	excluded := make(map[string]struct{}, len(resident))
	for _, id := range resident {
		excluded[id] = struct{}{}
	}
	n := 0
	for _, id := range s.coldIDs {
		if _, skip := excluded[id]; !skip {
			n++
		}
	}
	return n, nil
}

func (s *scale2400Store) VisitColdTodos(context.Context, time.Time, []string, func(string, int64, time.Time, time.Time, bool)) error {
	return nil
}

func (s *scale2400Store) TodoSessionHolders(context.Context, string, string) ([]string, error) {
	return nil, nil
}
func (s *scale2400Store) VisitTodoSessionDirs(context.Context, []string, func(string, string, string, string)) error {
	return nil
}
func (s *scale2400Store) LatestClosedTodo(context.Context, string, string) (string, error) {
	return "", nil
}
func (s *scale2400Store) TodoDetailsByID(_ context.Context, ids []string) ([]db.TodoDetail, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]db.TodoDetail, 0, len(ids))
	for _, id := range ids {
		if row, ok := s.todos[id]; ok {
			out = append(out, db.TodoDetail{ID: id, Notes: row.Notes})
		}
	}
	return out, nil
}
func (s *scale2400Store) TaskBriefWindow(context.Context, time.Time) ([]db.TaskBriefRow, map[string]db.TaskBriefHeader, []db.TaskBriefTodoRow, error) {
	s.queries.briefWindow.Add(1)
	return nil, map[string]db.TaskBriefHeader{}, nil, nil
}
func (s *scale2400Store) TaskBriefsByID(context.Context, []string) ([]db.TaskBriefRow, error) {
	return nil, nil
}
func (s *scale2400Store) TodoStagesByID(_ context.Context, ids []string, out any) error {
	s.queries.stagesByID.Add(1)
	s.mu.RLock()
	hook := s.onStagesRead
	s.mu.RUnlock()
	if hook != nil {
		hook()
	}
	m := make(map[string]json.RawMessage, len(ids))
	for _, id := range ids {
		if raw, ok := s.stages[id]; ok {
			m[id] = raw
		}
	}
	encoded, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return json.Unmarshal(encoded, out)
}
func (s *scale2400Store) PutTodoStage(context.Context, string, any, map[string]any) error { return nil }

func (s *scale2400Store) ListTodoStates(_ context.Context, ids []string) (map[string]db.TodoStateRow, error) {
	s.queries.stateChanges.Add(1)
	out := make(map[string]db.TodoStateRow, len(ids))
	for _, id := range ids {
		if row, ok := s.states[id]; ok {
			out[id] = row
		}
	}
	return out, nil
}

func (s *scale2400Store) ListTodoStateChanges(_ context.Context, ids []string, known map[string]string) (map[string]db.TodoStateRow, map[string]string, error) {
	s.queries.stateChanges.Add(1)
	changed := make(map[string]db.TodoStateRow)
	versions := make(map[string]string, len(ids))
	for _, id := range ids {
		ver, ok := s.stateVer[id]
		if !ok {
			continue
		}
		versions[id] = ver
		if known[id] != ver {
			changed[id] = s.states[id]
		}
	}
	return changed, versions, nil
}

func (s *scale2400Store) ListTodoRepositories(_ context.Context, ids []string) (map[string][]repository.TaskRepository, error) {
	s.queries.repos.Add(1)
	out := make(map[string][]repository.TaskRepository)
	for _, id := range ids {
		if rows, ok := s.repos[id]; ok {
			out[id] = slices.Clone(rows)
		}
	}
	return out, nil
}

func (s *scale2400Store) TodoRolePipeline(_ context.Context, id string) (*db.TodoRolePipelineRow, error) {
	if row, ok := s.pipelines[id]; ok {
		return row, nil
	}
	return nil, db.ErrTodoRolePipelineNotFound
}
func (s *scale2400Store) TodoRolePipelines(_ context.Context, ids []string) ([]*db.TodoRolePipelineRow, error) {
	s.queries.pipelines.Add(1)
	var out []*db.TodoRolePipelineRow
	for _, id := range ids {
		if row, ok := s.pipelines[id]; ok {
			out = append(out, row)
		}
	}
	return out, nil
}
func (s *scale2400Store) PutTodoRolePipeline(context.Context, string, json.RawMessage, int64, time.Time) (*db.TodoRolePipelineRow, error) {
	return nil, nil
}
func (s *scale2400Store) DeleteTodoRolePipeline(context.Context, string) error { return nil }

var _ records.WindowStore = (*scale2400Store)(nil)

func newScale2400Service(tb testing.TB) (*Service, *scale2400Store, *fleetDevs) {
	tb.Helper()
	now := time.Now().UTC()
	st := newScale2400Store(104, 2308, now)
	hub := newFakeHub()
	devs := newFleetDevs()
	devs.add("mac", "Mac")
	devs.setSessions("mac", []proto.Session{{
		SessionID:  "run_linked",
		Title:      "Linked worker",
		State:      proto.StateWorking,
		Status:     proto.StatusWorking,
		StateSince: now.Add(-time.Minute),
		UpdatedAt:  now,
		Activity:   "running tests",
	}})
	s := New(Options{Hub: hub, Store: func() Store { return st }, Devices: devs, Logf: func(string, ...any) {}})
	// Enable collaboration_roles feature so projectionPipelines exercises TodoRolePipelines as in production.
	on := true
	var cfg Settings
	cfg.Features.Try("collaboration_roles", &on)
	_ = st.PutSetting(context.Background(), settingsKey, cfg)
	if err := s.ensureTodosLoaded(context.Background()); err != nil {
		tb.Fatal(err)
	}
	if !s.todos.window.Enabled() {
		tb.Fatal("expected todo window to be enabled")
	}
	return s, st, devs
}

func doBenchReq(s *Service, target, inm string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Header.Set(RoleHeader, "full")
	if inm != "" {
		req.Header.Set("If-None-Match", inm)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	return w
}

func BenchmarkScale2400_Tasks304_Steady(b *testing.B) {
	s, st, _ := newScale2400Service(b)
	cold := doBenchReq(s, "/api/v1/tasks", "")
	if cold.Code != http.StatusOK {
		b.Fatalf("cold = %d %s", cold.Code, cold.Body)
	}
	var list struct {
		Counts struct {
			Open   int `json:"open"`
			Closed int `json:"closed"`
		} `json:"counts"`
	}
	if err := json.Unmarshal(cold.Body.Bytes(), &list); err != nil {
		b.Fatal(err)
	}
	if list.Counts.Open != 104 || list.Counts.Closed != 2308 {
		b.Fatalf("counts = %+v, want open=104 closed=2308", list.Counts)
	}
	etag := cold.Header().Get("ETag")
	st.resetCounts()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		res := doBenchReq(s, "/api/v1/tasks", etag)
		if res.Code != http.StatusNotModified {
			b.Fatalf("status = %d, want 304", res.Code)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(st.totalHeavyQueries())/float64(b.N), "heavy_q/op")
}

// BenchmarkScale2400_Tasks304_DuringSettleWindow reproduces the production settle-window bug:
// a linked run transitions (arming the 1s Settle window), one fresh GET /api/v1/tasks builds and
// returns 200 with the new ETag, and subsequent conditional GETs arrive before Settle finishes.
func BenchmarkScale2400_Tasks304_DuringSettleWindow(b *testing.B) {
	s, st, devs := newScale2400Service(b)
	if cold := doBenchReq(s, "/api/v1/tasks", ""); cold.Code != http.StatusOK {
		b.Fatalf("cold = %d", cold.Code)
	}
	// Trigger a linked-run state change (working -> needs_you) without running ViewSettle yet.
	now := time.Now().UTC()
	asking := []proto.Session{{
		SessionID:           "run_linked",
		Title:               "Linked worker",
		State:               proto.StateNeedsYou,
		Status:              proto.StatusBlocked,
		PendingInteractions: 1,
		Asks:                "Approve plan?",
		StateSince:          now,
		UpdatedAt:           now,
	}}
	devs.setSessions("mac", asking)
	s.viewBook.MarkMachine(s, "mac")

	// First GET builds fresh 200 with the updated needs_you state while Settle is still pending.
	// Stop the settle timer after the build (whose Differ call re-arms it) so the benchmark measures
	// conditional GETs strictly inside the settle window without the 1s timer firing mid-run.
	fresh := doBenchReq(s, "/api/v1/tasks", "")
	if fresh.Code != http.StatusOK {
		b.Fatalf("fresh = %d", fresh.Code)
	}
	s.viewBook.Stop()
	etag := fresh.Header().Get("ETag")
	st.resetCounts()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		res := doBenchReq(s, "/api/v1/tasks", etag)
		if res.Code != http.StatusNotModified {
			b.Fatalf("status = %d, want 304", res.Code)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(st.totalHeavyQueries())/float64(b.N), "heavy_q/op")
}

// BenchmarkScale2400_Tasks304_ConcurrentWith200Build runs concurrent conditional 304 GETs on /api/v1/tasks
// alongside continuous 200 list builds on /api/v1/todos (varying closed_limit so each 200 exercises a full
// list.build without mutating task state), verifying 304 stays fast and non-blocking under concurrent load.
func BenchmarkScale2400_Tasks304_ConcurrentWith200Build(b *testing.B) {
	s, _, _ := newScale2400Service(b)
	cold := doBenchReq(s, "/api/v1/tasks", "")
	if cold.Code != http.StatusOK {
		b.Fatalf("cold = %d", cold.Code)
	}
	etag := cold.Header().Get("ETag")
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				// Vary closed_limit across 50..99 to trigger continuous uncached /api/v1/todos 200 list builds
				// concurrently with steady 304 conditional GETs on /api/v1/tasks.
				res := doBenchReq(s, fmt.Sprintf("/api/v1/todos?closed_limit=%d", 50+(i%50)), "")
				if res.Code != http.StatusOK {
					return
				}
			}
		}
	}()
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			res := doBenchReq(s, "/api/v1/tasks", etag)
			if res.Code != http.StatusNotModified {
				b.Errorf("status = %d, want 304", res.Code)
				return
			}
		}
	})
	b.StopTimer()
	close(stop)
	<-done
}

func BenchmarkScale2400_Tasks200_Build(b *testing.B) {
	s, st, _ := newScale2400Service(b)
	// Warm once so steady-state caches (if any) are populated, then bump open-todo write seq each op.
	if cold := doBenchReq(s, "/api/v1/tasks", ""); cold.Code != http.StatusOK {
		b.Fatalf("warm = %d", cold.Code)
	}
	st.resetCounts()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		// Simulate an open todo edit invalidating the Projection cache and bumping todo_list_seq.
		st.seq.Add(1)
		s.revision.Changed()
		res := doBenchReq(s, "/api/v1/tasks", "")
		if res.Code != http.StatusOK {
			b.Fatalf("status = %d", res.Code)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(st.totalHeavyQueries())/float64(b.N), "heavy_q/op")
}

func BenchmarkScale2400_Todos200_BoundedListBuild(b *testing.B) {
	s, st, _ := newScale2400Service(b)
	if cold := doBenchReq(s, "/api/v1/todos?closed_limit=50", ""); cold.Code != http.StatusOK {
		b.Fatalf("warm = %d", cold.Code)
	}
	st.resetCounts()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		st.seq.Add(1)
		s.revision.Changed()
		res := doBenchReq(s, "/api/v1/todos?closed_limit=50", "")
		if res.Code != http.StatusOK {
			b.Fatalf("status = %d", res.Code)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(st.totalHeavyQueries())/float64(b.N), "heavy_q/op")
}

func BenchmarkScale2400_WorkspaceBoard200_Build(b *testing.B) {
	s, st, _ := newScale2400Service(b)
	port := briefTodoPort{s: s}
	if _, err := port.WorkspaceBoard(context.Background(), modapi.WorkspaceBoardQuery{}); err != nil {
		b.Fatal(err)
	}
	st.resetCounts()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		st.seq.Add(1)
		s.revision.Changed()
		if _, err := port.WorkspaceBoard(context.Background(), modapi.WorkspaceBoardQuery{}); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(st.totalHeavyQueries())/float64(b.N), "heavy_q/op")
}
