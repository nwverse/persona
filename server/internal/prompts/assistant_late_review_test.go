package prompts

import (
	"strings"
	"testing"
)

func TestLateReviewReminderToMainNeverAsksMainToReview(t *testing.T) {
	render := func(e SuperviseEntry) string {
		e.ID, e.Title, e.Kind = "todo_example", "Example task", "review_nudge"
		return RenderSupervise(Supervise{Entries: []SuperviseEntry{e}})
	}
	own := render(SuperviseEntry{Minutes: 130})
	if !strings.Contains(own, "用 task_review 复核") || strings.Contains(own, "agent_transfer") {
		t.Fatalf("supervisor's own reminder:\n%s", own)
	}
	late := render(SuperviseEntry{Minutes: 1500, LateSupervisor: &LateSupervisor{ID: "lead-conv"}})
	private := render(SuperviseEntry{LateSupervisor: &LateSupervisor{}})
	for _, text := range []string{late, private} {
		if strings.Contains(text, "task_review") || !strings.Contains(text, "你不能替它验收") || !strings.Contains(text, "agent_transfer") {
			t.Fatalf("main's reminder:\n%s", text)
		}
	}
	if !strings.Contains(late, "已等待验收 1500 分钟，负责它的主管（lead-conv）") || strings.Contains(private, "（）") || strings.Contains(private, "已等待验收") {
		t.Fatalf("late:\n%s\nprivate:\n%s", late, private)
	}
}
