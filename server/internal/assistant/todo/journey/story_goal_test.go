package journey

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestStoryGoalKeepsTrustedGoalAndDropsGuardrailDerivedGoal(t *testing.T) {
	const contaminated = "This Agent was start"
	const businessTitle = "Query Q4 revenue metrics"
	brief := func(goal string) *assistantwire.TodoJourneyBrief {
		return &assistantwire.TodoJourneyBrief{ID: "brief-1", Goal: goal, StartedBy: "assistant"}
	}
	for _, c := range []struct {
		name  string
		todo  Todo
		known bool
		text  string
		kind  assistantwire.TodoStoryEvidenceKind
		ref   string
	}{
		{
			name: "clean brief goal", todo: Todo{ID: "t1", Title: businessTitle, Brief: brief("Ship the owner story")},
			known: true, text: "Ship the owner story", kind: assistantwire.TodoStoryEvidenceBrief, ref: "brief:brief-1",
		},
		{
			name: "guardrail goal with clean business title", todo: Todo{ID: "t2", Title: businessTitle, Brief: brief(contaminated)},
			known: true, text: businessTitle, kind: assistantwire.TodoStoryEvidenceTask, ref: "todo:t2/title",
		},
		{
			name: "guardrail goal with truncated forty-rune sentence", todo: Todo{ID: "t3", Title: businessTitle, Brief: brief("This Agent was started automatically fro")},
			known: true, text: businessTitle, kind: assistantwire.TodoStoryEvidenceTask, ref: "todo:t3/title",
		},
		{
			name: "guardrail goal with guardrail title stays unknown", todo: Todo{ID: "t4", Title: contaminated, Brief: brief(contaminated)},
		},
		{
			name: "guardrail goal with empty title stays unknown", todo: Todo{ID: "t5", Title: "", Brief: brief(contaminated)},
		},
		{
			name: "no brief never falls back to the title", todo: Todo{ID: "t6", Title: businessTitle},
		},
		{
			name: "empty brief goal stays unknown", todo: Todo{ID: "t7", Title: businessTitle, Brief: brief("")},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			story := Build(Input{Todo: c.todo}).Story
			if story.Goal.Known != c.known || story.Goal.Text != c.text {
				t.Fatalf("goal = %+v, want text %q known=%t", story.Goal, c.text, c.known)
			}
			if c.known {
				if len(story.Goal.Evidence) != 1 || story.Goal.Evidence[0].Kind != c.kind || story.Goal.Evidence[0].Ref != c.ref {
					t.Fatalf("goal evidence = %+v, want %s %s", story.Goal.Evidence, c.kind, c.ref)
				}
			} else if len(story.Goal.Evidence) != 0 {
				t.Fatalf("unknown goal kept evidence: %+v", story.Goal.Evidence)
			}
		})
	}
}
