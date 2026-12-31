//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/db"
)

func TestQueueSweepClearsTerminalTodoBeforeQueueSpecificSkips(t *testing.T) {
	platformtest.CheckTerminalQueues(t, todoTestDB, pendingPlacementQueueKey, workspaceQueueKey, func(t *testing.T, database *db.DB) {
		s, _, _ := admissionHubOn(t, database)
		s.sweepAdmissionQueue(t.Context())
	})
}

func TestQueueSweepClearsPlacementCooldownWithEndedTodo(t *testing.T) {
	database := todoTestDB(t)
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

	s, _, _ := admissionHubOn(t, database)
	s.placementSched.cooldowns.Mark(todoID, "busy", at, time.Hour)
	if s.placementSched.cooldowns.Len() != 1 {
		t.Fatal("placement cooldown was not seeded")
	}
	s.sweepAdmissionQueue(ctx)
	if got := s.placementSched.cooldowns.Len(); got != 0 {
		t.Fatalf("placement cooldown entries = %d, want 0", got)
	}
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

func TestQueueSweepKeepsQueueWhenTodoColdReadFails(t *testing.T) {
	database := todoTestDB(t)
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
	s, _, _ := admissionHubOn(t, database)
	storeFn := func() Store { return store }
	s.storeFn.Store(&storeFn)
	if err := s.ensureTodosLoaded(ctx); err != nil {
		t.Fatal(err)
	}
	s.todos.mu.Lock()
	delete(s.todos.todos, todoID)
	s.todos.mu.Unlock()

	var logs []string
	s.logf = func(format string, args ...any) {
		logs = append(logs, fmt.Sprintf(format, args...))
	}
	s.sweepAdmissionQueue(ctx)

	plan, err := database.TaskPlan(ctx, planID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(plan.Tasks), `"queue"`) || !strings.Contains(string(plan.Tasks), `"gateway_quota_wait"`) {
		t.Fatalf("queue was removed after an uncertain todo read: %s", plan.Tasks)
	}
	if len(logs) == 0 || !strings.Contains(strings.Join(logs, "\n"), "read todo") {
		t.Fatalf("cold-read error was not logged: %v", logs)
	}
}
