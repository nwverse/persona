package platformtest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/db"
)

// RestartTodos shares task state between successive managers in tests.
type RestartTodos struct {
	mu        *sync.Mutex
	todos     map[string]db.TodoRow
	agents    []db.TodoAgentRow
	decisions []db.TodoDecisionRow
}

func NewRestartTodos(mu *sync.Mutex, rows map[string]db.TodoRow) *RestartTodos {
	return &RestartTodos{mu: mu, todos: rows}
}

func (s *RestartTodos) ListTodos(context.Context) ([]db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]db.TodoRow, 0, len(s.todos))
	for _, r := range s.todos {
		out = append(out, r)
	}
	return out, nil
}

func (s *RestartTodos) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) {
	return nil, nil
}

func (s *RestartTodos) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.agents), nil
}

func (s *RestartTodos) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	return map[string]db.TodoThread{}, nil
}

func (s *RestartTodos) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	return map[string]db.TodoSource{}, nil
}

func (s *RestartTodos) CreateTodo(_ context.Context, r db.TodoRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.todos[r.ID] = r
	return nil
}

func (s *RestartTodos) EditTodo(_ context.Context, id string, edit db.TodoEdit, updatedAt time.Time) (*db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.todos[id]
	if !ok {
		return nil, nil
	}
	if edit.Title != nil {
		r.Title = *edit.Title
	}
	if edit.DirectionID != nil {
		r.DirectionID, r.DirectionStored = *edit.DirectionID, true
	}
	if edit.Notes != nil {
		r.Notes = *edit.Notes
	}
	if edit.Done != nil {
		if *edit.Done {
			t := updatedAt
			r.DoneAt = &t
		} else {
			r.DoneAt = nil
		}
	}
	r.UpdatedAt = updatedAt
	s.todos[id] = r
	return &r, nil
}

func (s *RestartTodos) DeleteTodo(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.todos, id)
	s.agents = slices.DeleteFunc(s.agents, func(a db.TodoAgentRow) bool { return a.TodoID == id })
	return nil
}

func (s *RestartTodos) LinkTodoAgentWithSource(_ context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, linkedAt time.Time, _ ...*db.TodoRun) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.agents = append(s.agents, db.TodoAgentRow{
		TodoID: todoID, MachineID: machineID, SessionID: sessionID, LinkedAt: linkedAt, Title: title, Cwd: cwd, Agent: agent,
		StartError: startError, Source: source, Via: via,
	})
	return nil, nil
}

func (s *RestartTodos) UpdateTodoAgentSnapshot(_ context.Context, machineID, sessionID, title, startError string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.agents {
		if s.agents[i].MachineID == machineID && s.agents[i].SessionID == sessionID {
			if title != "" {
				s.agents[i].Title = title
			}
			s.agents[i].StartError = startError
		}
	}
	return nil
}

func (s *RestartTodos) InsertTodoDecision(_ context.Context, r db.TodoDecisionRow) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.decisions = append(s.decisions, r)
	return true, nil
}

func (s *RestartTodos) ListTodoDecisions(_ context.Context, todoID string, _ bool) ([]db.TodoDecisionRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TodoDecisionRow
	for _, d := range s.decisions {
		if d.TodoID == todoID {
			out = append(out, d)
		}
	}
	return out, nil
}

func (st *RestartTodos) FailTodo(_ context.Context, id, startError string, at time.Time, _ ...*db.TodoRun) (*db.TodoRow, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	r, ok := st.todos[id]
	if !ok {
		return nil, nil
	}
	r.DoneAt = &at
	r.StartError = startError
	r.UpdatedAt = at
	st.todos[id] = r
	cp := r
	return &cp, nil
}

type QueueReleaseFault struct {
	*db.DB
	Failed bool
}

func (st *QueueReleaseFault) CompareTaskQueue(ctx context.Context, id string, index int, todoID string, before, after, placement json.RawMessage, run *db.TodoRun, at time.Time, gate *db.TodoDispatchGate) (bool, error) {
	if !st.Failed {
		st.Failed = true
		return false, errors.New("temporary queue write failure")
	}
	return st.DB.CompareTaskQueue(ctx, id, index, todoID, before, after, placement, run, at, gate)
}

// SettlementFaults injects failures after launch, or a competing writer just before settlement.
type SettlementFaults struct {
	*db.DB
	Reads, Writes atomic.Int32
	BeforeFail    func()
	AfterLink     func()
	Receipts      atomic.Int32
}

func (s *SettlementFaults) TaskPlan(ctx context.Context, id string) (*db.TaskPlanRow, error) {
	if s.Reads.Load() > 0 && s.Reads.Add(-1) >= 0 {
		return nil, errors.New("temporary read failure")
	}
	return s.DB.TaskPlan(ctx, id)
}
func (s *SettlementFaults) EditStartedPlanTask(ctx context.Context, id string, i int, edit func(json.RawMessage) (json.RawMessage, error)) (*db.TaskPlanRow, bool, error) {
	return s.DB.EditStartedPlanTask(ctx, id, i, func(raw json.RawMessage) (json.RawMessage, error) {
		out, err := edit(raw)
		if bytes.Contains(out, []byte("assistant-tasks.runtime_busy_queued")) && s.Writes.Load() > 0 && s.Writes.Add(-1) >= 0 {
			return nil, errors.New("temporary write failure")
		}
		return out, err
	})
}
func (s *SettlementFaults) FailTodo(c context.Context, id, msg string, at time.Time, runs ...*db.TodoRun) (*db.TodoRow, error) {
	if s.BeforeFail != nil {
		s.BeforeFail()
	}
	return s.DB.FailTodo(c, id, msg, at, runs...)
}
func (s *SettlementFaults) FailTodoForPlanTask(c context.Context, id, msg string, at time.Time, plan string, i int, key string, runs ...*db.TodoRun) (*db.TodoRow, error) {
	if s.BeforeFail != nil {
		s.BeforeFail()
	}
	return s.DB.FailTodoForPlanTask(c, id, msg, at, plan, i, key, runs...)
}

// RestartPlans exposes just plan persistence when sharing a test store across managers.
type RestartPlans interface {
	CreateTaskPlan(context.Context, db.TaskPlanRow) error
	TaskPlan(context.Context, string) (*db.TaskPlanRow, error)
	TaskPlansByID(context.Context, []string) ([]db.TaskPlanRow, error)
	UpdateTaskPlan(context.Context, string, string, string, json.RawMessage, time.Time) (bool, error)
	TaskPlansQueued(context.Context, time.Time) ([]db.TaskPlanRow, error)
}

func (s *SettlementFaults) AppendFeed(ctx context.Context, row db.FeedRow) error {
	if row.Kind == "receipt" {
		s.Receipts.Add(1)
	}
	return s.DB.AppendFeed(ctx, row)
}

func (s *SettlementFaults) LinkTodoAgentForPlanTask(ctx context.Context, id, machine, session, title, cwd, agent, failure, source, via string, done bool, at time.Time, plan string, index int, key string, runs ...*db.TodoRun) ([]string, error) {
	ids, err := s.DB.LinkTodoAgentForPlanTask(ctx, id, machine, session, title, cwd, agent, failure, source, via, done, at, plan, index, key, runs...)
	if err == nil && s.AfterLink != nil {
		s.AfterLink()
	}
	return ids, err
}

// QueueRunFault fails one preflight write before a launch reaches the node.
type QueueRunFault struct{ FailQueueOnce atomic.Bool }

func (st *QueueRunFault) ReadTodoRun(_ context.Context, _ string) (db.TodoRun, error) {
	return db.TodoRun{}, nil
}

func (st *QueueRunFault) QueueTodoRun(_ context.Context, _ string, _ bool, expected *db.TodoRun) (db.TodoRun, error) {
	if st.FailQueueOnce.CompareAndSwap(true, false) {
		return db.TodoRun{}, errors.New("transient dispatch store error")
	}
	if expected != nil {
		return *expected, nil
	}
	return db.TodoRun{}, nil
}

// WaitForStarts waits until every async start a sweep launched has finished its queue bookkeeping, using a ticker so
// high-load CI runs do not spin in a hot yield loop while keeping zero fixed sleeps.
func WaitForStarts(t testing.TB, pending func() bool) {
	t.Helper()
	if !pending() {
		return
	}
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	for {
		select {
		case <-tick.C:
			if !pending() {
				return
			}
		case <-timeout.C:
			t.Fatal("timed out waiting for queued starts to settle")
		}
	}
}

// CheckTerminalQueues exercises persisted pre-cleanup queues with a live sibling.
func CheckTerminalQueues(t *testing.T, open func(testing.TB) *db.DB, pendingPlacementQueueKey, workspaceQueueKey string, sweep func(*testing.T, *db.DB)) {
	tests := []struct {
		name  string
		queue map[string]any
		end   func(context.Context, *db.DB, string, time.Time) error
	}{
		{
			name: "claimed after completion",
			queue: map[string]any{
				"key": "todo_blockers", "claimed": true,
				"queued_at": "2026-12-29T00:00:00Z", "next_at": "2026-12-29T00:00:00Z",
			},
			end: func(ctx context.Context, database *db.DB, id string, at time.Time) error {
				done := true
				_, err := database.EditTodo(ctx, id, db.TodoEdit{Done: &done}, at.Add(time.Minute))
				return err
			},
		},
		{
			name: "deleted pending placement",
			queue: map[string]any{
				"key": pendingPlacementQueueKey, "claimed": false,
				"queued_at": "2026-12-29T00:00:00Z", "next_at": "2026-12-29T00:00:00Z",
			},
			end: func(ctx context.Context, database *db.DB, id string, _ time.Time) error {
				return database.DeleteTodo(ctx, id)
			},
		},
		{
			name: "cancelled workspace claim",
			queue: map[string]any{
				"key": workspaceQueueKey, "claimed": true,
				"queued_at": "2026-12-29T00:00:00Z", "next_at": "2026-12-29T00:00:00Z",
			},
			end: func(ctx context.Context, database *db.DB, id string, at time.Time) error {
				_, err := database.CancelTodo(ctx, id, "cancelled", nil, at.Add(time.Minute))
				return err
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			database := open(t)
			ctx := t.Context()
			at := time.Now().UTC().Truncate(time.Microsecond)
			suffix := fmt.Sprintf("%d", at.UnixNano())
			todoID, planID := "todo_stale_"+suffix, "plan_stale_"+suffix
			if err := database.CreateTodo(ctx, db.TodoRow{ID: todoID, Title: "target", Origin: "conv1", PlanID: planID, CreatedAt: at, UpdatedAt: at}); err != nil {
				t.Fatal(err)
			}
			siblingID := todoID + "_sibling"
			if err := database.CreateTodo(ctx, db.TodoRow{ID: siblingID, Title: "sibling", Origin: "conv1", PlanID: planID, CreatedAt: at, UpdatedAt: at}); err != nil {
				t.Fatal(err)
			}
			tasks := []map[string]any{
				{"title": "target", "todo_id": todoID, "queue": tc.queue},
				{"title": "sibling", "todo_id": siblingID, "queue": map[string]any{"key": "todo_blockers", "claimed": true}},
			}
			raw, err := json.Marshal(tasks)
			if err != nil {
				t.Fatal(err)
			}
			if err := database.CreateTaskPlan(ctx, db.TaskPlanRow{ID: planID, Conversation: "conv1", Tasks: raw, State: "started", CreatedAt: at, UpdatedAt: at}); err != nil {
				t.Fatal(err)
			}
			if err := tc.end(ctx, database, todoID, at); err != nil {
				t.Fatal(err)
			}
			// Recreate the durable shape written by an older manager before the terminal cleanup existed.
			if err := database.Transaction(ctx, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `UPDATE task_plans SET tasks = $2::jsonb, has_queue = true, updated_at = clock_timestamp() WHERE id = $1`, planID, raw)
				return err
			}); err != nil {
				t.Fatal(err)
			}

			sweep(t, database)

			plan, err := database.TaskPlan(ctx, planID)
			if err != nil {
				t.Fatal(err)
			}
			var stored []struct {
				Queue json.RawMessage `json:"queue"`
			}
			if err := json.Unmarshal(plan.Tasks, &stored); err != nil {
				t.Fatal(err)
			}
			if len(stored) != 2 || len(stored[0].Queue) != 0 || len(stored[1].Queue) == 0 {
				t.Fatalf("target queue must clear and sibling queue remain: %s", plan.Tasks)
			}
			var hasQueue bool
			if err := database.QueryRow(ctx, `SELECT has_queue FROM task_plans WHERE id = $1`, planID).Scan(&hasQueue); err != nil {
				t.Fatal(err)
			}
			if !hasQueue {
				t.Fatalf("sibling queue must keep has_queue true: %s", plan.Tasks)
			}
		})
	}
}

func SeedEndedPlacement(t *testing.T, database *db.DB) (string, time.Time) {
	t.Helper()
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	todoID, planID := "todo_placement_cooldown", "plan_placement_cooldown"
	if err := database.CreateTodo(ctx, db.TodoRow{ID: todoID, Title: "target", Origin: "conv1", PlanID: planID, CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`[{"title":"target","todo_id":"` + todoID + `","queue":{"key":"pending_placement","claimed":false}}]`)
	if err := database.CreateTaskPlan(ctx, db.TaskPlanRow{ID: planID, Conversation: "conv1", Tasks: raw, State: "started", CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	done := true
	if _, err := database.EditTodo(ctx, todoID, db.TodoEdit{Done: &done}, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := database.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE task_plans SET tasks = $2::jsonb, has_queue = true WHERE id = $1`, planID, raw)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return todoID, at
}

type failingTodoGroupStore struct {
	*repositorystore.Store
	todoID string
	err    error
}

func (s *failingTodoGroupStore) TodoGroup(ctx context.Context, id string) ([]string, error) {
	if id == s.todoID {
		return nil, s.err
	}
	return s.Store.TodoGroup(ctx, id)
}

func SeedColdQueue(t *testing.T, database *db.DB) (*failingTodoGroupStore, string, string) {
	t.Helper()
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	todoID, planID := "todo_cold_read_error", "plan_cold_read_error"
	if err := database.CreateTodo(ctx, db.TodoRow{ID: todoID, Title: "target", Origin: "conv1", PlanID: planID, CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`[{"title":"target","todo_id":"` + todoID + `","queue":{"key":"gateway_quota_wait","claimed":true}}]`)
	if err := database.CreateTaskPlan(ctx, db.TaskPlanRow{ID: planID, Conversation: "conv1", Tasks: raw, State: "started", CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	readErr := errors.New("injected cold-read failure")
	store := &failingTodoGroupStore{Store: repositorystore.New(database), todoID: todoID, err: readErr}
	return store, todoID, planID
}

// ClosedAdmissionStore injects a read failure or a replacement after the scan.
type ClosedAdmissionStore struct {
	*db.DB
	readErr error
	replace func()
}

func (s *ClosedAdmissionStore) GetTodo(ctx context.Context, id string) (*db.TodoRow, error) {
	if s.readErr != nil {
		return nil, s.readErr
	}
	return s.DB.GetTodo(ctx, id)
}

func (s *ClosedAdmissionStore) EditStartedPlanTask(ctx context.Context, id string, index int, edit func(json.RawMessage) (json.RawMessage, error)) (*db.TaskPlanRow, bool, error) {
	if s.replace != nil {
		s.replace()
	}
	return s.DB.EditStartedPlanTask(ctx, id, index, edit)
}

// CheckStaleAdmissions restores the receipt an older writer would leave behind.
func CheckStaleAdmissions(t *testing.T, open func(testing.TB) *db.DB, scan func(*testing.T, *ClosedAdmissionStore, bool) error) {
	for _, phase := range []string{"startup", "sweep"} {
		for _, action := range []string{"reopen", "delete", "read-error", "replace"} {
			t.Run(phase+"/"+action, func(t *testing.T) {
				ctx, at := t.Context(), time.Now().UTC()
				st := &ClosedAdmissionStore{DB: open(t)}
				const task = `[{"todo_id":"target","todo_run":{"run_epoch":1},"start_op_id":"old","closed_admission":{"key":"load","claimed":true,"reconnect_machine":"busy"}}]`
				if err := st.CreateTodo(ctx, db.TodoRow{ID: "target", Title: "task", Origin: "conv1", PlanID: "plan", CreatedAt: at, UpdatedAt: at}); err != nil {
					t.Fatal(err)
				}
				for _, done := range []bool{true, false} {
					if _, err := st.EditTodo(ctx, "target", db.TodoEdit{Done: &done}, at.Add(time.Second)); err != nil {
						t.Fatal(err)
					}
				}
				want := ""
				switch action {
				case "delete":
					if err := st.DeleteTodo(ctx, "target"); err != nil {
						t.Fatal(err)
					}
				case "read-error":
					st.readErr, want = errors.New("temporary read failure"), "old"
				case "replace":
					want = "new"
					st.replace = func() {
						raw := bytes.ReplaceAll([]byte(task), []byte(`"old"`), []byte(`"new"`))
						if ok, err := st.UpdateTaskPlan(ctx, "plan", "started", "started", raw, time.Now()); err != nil || !ok {
							t.Fatalf("replace: %v", err)
						}
					}
				}
				if err := st.CreateTaskPlan(ctx, db.TaskPlanRow{ID: "plan", Conversation: "conv1", Tasks: []byte(task), State: "started", CreatedAt: at, UpdatedAt: at}); err != nil {
					t.Fatal(err)
				}
				err := scan(t, st, phase == "startup")
				if phase == "startup" && !errors.Is(err, st.readErr) {
					t.Fatalf("recovery: %v", err)
				}
				row, err := st.TaskPlan(ctx, "plan")
				if err != nil {
					t.Fatal(err)
				}
				var tasks []map[string]any
				if err := json.Unmarshal(row.Tasks, &tasks); err != nil {
					t.Fatal(err)
				}
				op, _ := tasks[0]["start_op_id"].(string)
				if op != want || (tasks[0]["closed_admission"] != nil) != (want != "") || tasks[0]["queue"] != nil {
					t.Fatalf("unexpected settlement: %s", row.Tasks)
				}
			})
		}
	}
}
