//go:build !assistant_shard || assistant_task

package assistant

import (
	"testing"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
)

// A nonempty per-candidate declaration survives into the plan; missing or empty coverage names the exact to-do.

func TestUserCheckScopeExpansionRestartsOriginalTask(t *testing.T) {
	s, _, todo := acceptedForUserCheck(t)
	old := askOf(s, todo.ID)
	if old == nil {
		t.Fatal("no personal verification")
	}
	criteria := append([]string{}, todo.Supervision.DoneWhen...)
	criteria = append(criteria, "The chart also includes the new comparison")
	got, refused := tool(t, s, "task_scope", map[string]any{"todo_id": todo.ID, "change": "Include the new comparison", "why": "The owner added a requirement", "done_when": criteria})
	if refused {
		t.Fatal(got)
	}
	cur := todoNow(s, todo.ID)
	if cur.DoneAt != nil || cur.Supervision.StateOf(cur) == todobook.ReviewUserCheck || cur.ReopenedAt == nil || len(cur.Supervision.DoneWhen) != len(criteria) {
		t.Fatalf("scope did not restart work: %+v", cur)
	}
	if len(cur.Agents) != len(todo.Agents) || cur.Agents[0].SessionID != todo.Agents[0].SessionID {
		t.Fatal("original Agent changed")
	}
	if result, err := s.acceptTry(t.Context(), todo.ID, old.MessageID); err != nil || result.taken {
		t.Fatalf("old Pass remains usable: %+v %v", result, err)
	}
}
