//go:build !assistant_shard || assistant_task

package assistant

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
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
	todoID, at := platformtest.SeedEndedPlacement(t, database)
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

func TestQueueSweepKeepsQueueWhenTodoColdReadFails(t *testing.T) {
	database := todoTestDB(t)
	ctx := t.Context()
	store, todoID, planID := platformtest.SeedColdQueue(t, database)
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
