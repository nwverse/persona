package schedule

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

func TestScheduledPromptLabelsKeepReferenceOnlyTasksVisible(t *testing.T) {
	s := newStorelessL4(t, newFakeHubL4().withMachine())
	refs := `<persona-context kind="skill" ref="review">Review</persona-context>`
	for _, tc := range []struct {
		name, repeat, title, prompt, label string
		selections                         bool
	}{
		{"interval with only references", RepeatInterval, "", refs, "Scheduled task", true},
		{"cron with only references", RepeatCron, "", refs + "\n\n  ", "Scheduled task", true},
		{"explicit title wins", RepeatInterval, "My review", refs, "My review", true},
		{"selected prompt with text", RepeatCron, "", refs + "\n\nReview drafts", "Review drafts", true},
		{"ordinary text", RepeatInterval, "", "Check the build", "Check the build", false},
		{"follow-up", RepeatOnce, "", refs, "Follow-up", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := Task{ID: "review", Title: tc.title, Repeat: tc.repeat, Enabled: true, Prompt: tc.prompt,
				PromptSelections: tc.selections, EveryMinutes: 30, Cron: "@hourly"}
			if got := task.LabelIn(i18n.En); got != tc.label {
				t.Errorf("display label = %q, want %q", got, tc.label)
			}
			label := TaskMessageSource(task).Title
			setTasks(s, task)
			if views := s.TaskViews(t.Context()); len(views) != 1 || views[0].Label != label {
				t.Errorf("task snapshot does not carry run label %q: %+v", label, views)
			}
			now := time.Now()
			header := TaskPrompt(task, now, now, time.UTC, false, false, false)
			if label == "" || !strings.Contains(header, label) {
				t.Errorf("schedule header %q does not carry run label %q", header, label)
			}
		})
	}
}
