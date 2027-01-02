package integration_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
)

// TestFollowUpModeDecideKeepsSeparateDecisionOpen protects the generic deferred-scope
// follow-up flow: accepting a parent with follow_up_mode=decide records the mode and
// leaves the linked follow-up's owner decision open, distinct from the parent's own
// user verification ask. It is independent of the removed investigation findings gate.
func TestFollowUpModeDecideKeepsSeparateDecisionOpen(t *testing.T) {
	const criterion = "Confirm root cause of the display bug"
	const deferred = "Owner to decide whether to fix the display bug"
	metCheck := []map[string]any{{
		"criterion": criterion,
		"met":       true,
		"evidence":  "Root cause confirmed from logs.",
	}}

	fx := newDispositionFixture(t)
	fx.seedInvestigation("todo_parent", "Investigate display bug", "conv1", "conv1", []string{criterion}, false)
	fx.seedTodo(db.TodoRow{
		ID:     "todo_repair",
		Title:  "Fix display bug",
		Notes:  "Ask the owner before opening a PR.",
		Origin: "conv1",
		PartOf: "todo_parent",
	}, nil)

	if res := fx.tool("conv1", "task_review", fx.repairDecisionArgs("todo_repair")); res.IsError {
		t.Fatalf("needs_user on linked follow-up child failed: %+v", res)
	}
	repairAskedAt, _, repairOpen := fx.readAsk("todo_repair")
	if !repairOpen || repairAskedAt == "" {
		t.Fatalf("expected open repair decision ask on todo_repair; asked=%q open=%v", repairAskedAt, repairOpen)
	}

	accRes := fx.tool("conv1", "task_review", map[string]any{
		"todo_id":           "todo_parent",
		"verdict":           "accepted",
		"user_check":        true,
		"checks":            metCheck,
		"note":              "Root cause verified.",
		"deferred_scope":    deferred,
		"follow_up_todo_id": "todo_repair",
		"follow_up_mode":    taskapp.FollowUpModeDecide,
	})
	if accRes.IsError {
		t.Fatalf("accepted with decision-backed follow-up failed: %+v", accRes)
	}
	if len(accRes.Content) == 0 || !strings.Contains(accRes.Content[0].Text, "Separate repair decision remains open on todo_repair") {
		t.Fatalf("acceptance response did not distinguish the separate repair decision: %+v", accRes)
	}

	parentAskedAt, parentHow, parentOpen := fx.readAsk("todo_parent")
	if !parentOpen || parentAskedAt == "" {
		t.Fatalf("expected open report verification ask on todo_parent; asked=%q open=%v", parentAskedAt, parentOpen)
	}
	if !strings.Contains(strings.ToLower(parentHow), "separate repair decision") && !strings.Contains(parentHow, "独立的修复决策") {
		t.Fatalf("report verification How text did not distinguish report vs repair decision: %q", parentHow)
	}

	sups, err := fx.store.ListTodoSupervision(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var savedReviews []struct {
		FollowUpMode string `json:"follow_up_mode"`
	}
	for _, sup := range sups {
		if sup.TodoID == "todo_parent" {
			if err := json.Unmarshal(sup.Reviews, &savedReviews); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(savedReviews) == 0 || savedReviews[len(savedReviews)-1].FollowUpMode != taskapp.FollowUpModeDecide {
		t.Fatalf("follow_up_mode not persisted in parent supervision: %+v", savedReviews)
	}

	// The parent's owner verification does not close the separate repair ask.
	if _, _, stillOpen := fx.readAsk("todo_repair"); !stillOpen {
		t.Fatal("separate repair decision closed with the parent report verification")
	}
}
