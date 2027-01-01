//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// agent_start carries the wrapped prompt the auto-started Inbox Agent launches with; the guardrail wrapper must not
// become the to-do title, notes or brief goal. This is the input executeInboxAgentConfirm hands to agent_start.
func TestAgentStartAutoGuardrailPromptDoesNotBecomeTaskTitleOrGoal(t *testing.T) {
	s, _ := newQuietService(t)
	ctx := context.Background()
	const instruction = "Query Q4 revenue metrics and produce a local markdown summary table"
	args, _ := json.Marshal(map[string]any{"machine": "box", "cwd": "/code/app", "prompt": inboxautoagent.WrapPrompt(instruction)})
	if _, err := s.runTool(ctx, "server", "conv1", "agent_start", args); err != nil {
		t.Fatal(err)
	}
	todo := onlyTodo(s)
	brief, ok := s.tbriefs.OfTodo(s, todo.ID)
	if !ok {
		t.Fatal("no brief")
	}
	if inboxautoagent.GuardrailDerived(todo.Title) || !strings.HasPrefix(todo.Title, "Query Q4 revenue") {
		t.Fatalf("to-do title = %q, want the task instruction", todo.Title)
	}
	if todo.Notes != instruction {
		t.Fatalf("to-do notes = %q, want %q", todo.Notes, instruction)
	}
	if brief.Goal != todo.Title || inboxautoagent.GuardrailDerived(brief.Goal) {
		t.Fatalf("brief goal = %q, want clean title %q", brief.Goal, todo.Title)
	}
	story, err := taskWorkspaceOf(s).TodoStory(ctx, todo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !story.Goal.Known || story.Goal.Text != todo.Title || len(story.Goal.Evidence) != 1 ||
		story.Goal.Evidence[0].Kind != assistantwire.TodoStoryEvidenceBrief {
		t.Fatalf("story goal = %+v, want clean brief goal %q", story.Goal, todo.Title)
	}
}

// A brief already written with a guardrail-derived goal keeps showing a clean existing business title, or reports
// the goal unknown, and never reads the raw prompt or notes as the goal.
func TestTodoStoryDropsStoredGuardrailGoal(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name, title, want string
		known             bool
	}{
		{"clean existing title", "Query Q4 revenue metrics", "Query Q4 revenue metrics", true},
		{"contaminated title", "This Agent was start", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _ := newQuietService(t)
			todo, err := s.createTodo(ctx, c.title, "raw prompt and notes are not a goal", "conv1", "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.tbriefs.Create(ctx, s, briefs.BriefRecord{Goal: "This Agent was start", StartedBy: briefs.ByUnknown}, todo.ID); err != nil {
				t.Fatal(err)
			}
			story, err := taskWorkspaceOf(s).TodoStory(ctx, todo.ID)
			if err != nil {
				t.Fatal(err)
			}
			if story.Goal.Known != c.known || story.Goal.Text != c.want {
				t.Fatalf("story goal = %+v, want %q known=%t", story.Goal, c.want, c.known)
			}
			if c.known {
				if len(story.Goal.Evidence) != 1 || story.Goal.Evidence[0].Kind != assistantwire.TodoStoryEvidenceTask ||
					story.Goal.Evidence[0].Ref != "todo:"+todo.ID+"/title" {
					t.Fatalf("story goal evidence = %+v, want the task title record", story.Goal.Evidence)
				}
			} else if len(story.Goal.Evidence) != 0 {
				t.Fatalf("unknown goal kept evidence: %+v", story.Goal.Evidence)
			}
		})
	}
}
