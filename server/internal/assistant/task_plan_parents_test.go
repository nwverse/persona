//go:build !assistant_shard || assistant_task

package assistant

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestTaskPlanParentPreviewAndExplicitSelection(t *testing.T) {
	const issue = "https://github.com/example/project/issues/17"
	s, f, database, matched := repositoryDuplicateService(t, issue)
	ctx := t.Context()
	f.setSessions("server", proto.Session{SessionID: "conv1", Assistant: true}, proto.Session{SessionID: "other", Assistant: true})
	if _, err := s.sessions(ctx, "server"); err != nil {
		t.Fatal(err)
	}
	root, err := s.createTodo(ctx, "Parser project", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	pieceTool(t, s, "conv1", "todo_update", map[string]any{"id": matched.ID, "part_of": root.ID})
	foreign, err := s.createTodo(ctx, matched.Title, "", "other", "")
	if err != nil {
		t.Fatal(err)
	}
	addRepositoryDuplicateLinks(t, s, foreign.ID, issue)
	s.todos.mu.Lock()
	s.todos.activeBySession[[2]string{"server", "conv1"}] = matched.ID
	s.todos.mu.Unlock()

	preview := func(fields map[string]any) planParentPreview {
		t.Helper()
		input := briefTask(fields)
		input["preview_parents"] = true
		got, failed := tool(t, s, "task_plan", input)
		_, raw, found := strings.Cut(got, "\n")
		var rows []planParentPreview
		if failed || !found || json.Unmarshal([]byte(raw), &rows) != nil || len(rows) != 1 {
			t.Fatalf("expected a parent preview, got %q", got)
		}
		assertRepositoryDuplicateNoDispatch(t, s, f, database, 0, 3)
		return rows[0]
	}
	fields := map[string]any{"title": matched.Title + " tests", "prompt": "Check parser test coverage at " + issue}
	row := preview(fields)
	if !row.ConfirmParent || len(row.ParentCandidates) != 1 {
		t.Fatalf("expected one root to confirm: %+v", row)
	}
	candidate := row.ParentCandidates[0]
	if candidate.TodoID != matched.ID || candidate.SuggestedPartOf != root.ID ||
		len(candidate.Evidence) != 3 || candidate.Evidence[0].Kind != "source_task" ||
		candidate.Evidence[1] != (planParentEvidence{"repository_link", issue}) || candidate.Evidence[2].Kind != "possible_duplicate" {
		t.Fatalf("wrong parent or evidence: %+v", candidate)
	}
	fields["part_of"] = root.ID
	if explicit := preview(fields); explicit.PartOf != root.ID || explicit.ConfirmParent || len(explicit.ParentCandidates) != 0 {
		t.Fatalf("preview should preserve an explicit choice: %+v", explicit)
	}
	fields["distinct_from"] = []TaskDistinctFrom{
		{TodoID: matched.ID, Reason: "Independent test coverage review"},
		{TodoID: foreign.ID, Reason: "Independent test coverage review"},
	}
	fields["owner_step"] = "irreversible"
	out, failed := tool(t, s, "task_plan", briefTask(fields))
	if failed {
		t.Fatal(out)
	}
	plans, err := database.TaskPlans(ctx, "conv1")
	if err != nil || len(plans) != 1 {
		t.Fatalf("dispatch should save exactly one plan: %v, %v", plans, err)
	}
	plan, err := s.loadPlan(ctx, plans[0].ID)
	if err != nil || len(plan.Tasks) != 1 || plan.Tasks[0].PartOf != root.ID {
		t.Fatalf("saved plan did not retain the explicit parent: %+v, %v", plan, err)
	}
	delete(fields, "part_of")
	fields["title"] = "Independent regression check"
	out, failed = tool(t, s, "task_plan", briefTask(fields))
	if failed {
		t.Fatal(out)
	}
	plans, err = database.TaskPlans(ctx, "conv1")
	if err != nil || len(plans) != 2 {
		t.Fatalf("expected a second plan: %v, %v", plans, err)
	}
	for _, saved := range plans {
		if saved.ID == plan.ID {
			continue
		}
		independent, err := s.loadPlan(ctx, saved.ID)
		if err != nil || len(independent.Tasks) != 1 || independent.Tasks[0].PartOf != "" {
			t.Fatalf("normal dispatch inferred a parent: %+v, %v", independent, err)
		}
	}
}
