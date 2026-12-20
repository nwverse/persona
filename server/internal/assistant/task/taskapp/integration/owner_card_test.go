package integration_test

import (
	"strings"
	"testing"
)

func TestOwnerCardSharedReviewReservation(t *testing.T) {
	s, _, id, _ := setupSupervisedStaleEnv(t, `{"verdict":"done","reason":"done"}`)
	review := map[string]any{
		"todo_id": id, "verdict": "needs_user", "why_owner": "priority",
		"prior_decision": "none", "new_context": "Both designs passed testing",
		"headline": "Pick approach", "recommend": "Option A", "cost_of_waiting": "Delays release",
		"options": []map[string]string{
			{"label": "Option A", "leads_to": "Keep existing API"},
			{"label": "Option B", "leads_to": "Add new endpoint"},
		},
	}
	call := func(name string, args map[string]any, want string) {
		t.Helper()
		_, err := runToolOn(t, s, "server", "main0001", name, args)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Fatalf("%s expected %q, got %v", name, want, err)
		}
	}
	call("task_review", review, "")
	review["new_context"] = "A third region is ready"
	call("task_review", review, "pending")
	call("ask_user", map[string]any{
		"todo_id": id, "why_owner": "priority", "wait": false,
		"prior_decision": "none", "new_context": "Both designs passed testing",
		"questions": []map[string]any{{
			"question": "Pick APPROACH?", "recommend": "Option B",
			"options": []map[string]string{{"label": "Option B"}, {"label": "Option A"}},
		}},
	}, "pending")
	if got := len(readStaleTodo(t, s, id).Supervision.Reviews); got != 1 {
		t.Fatalf("recorded %d reviews", got)
	}
}
