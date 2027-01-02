package schedule

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantskills"
)

func TestTaskInputDoesNotStartCleanRoundWithSelections(t *testing.T) {
	for _, kind := range []string{"file", "skill"} {
		t.Run(kind, func(t *testing.T) {
			task := Task{PromptSelections: true, Prompt: `<persona-context kind="` + kind + `">Selection</persona-context> Read the notes`}
			if task.ownerRoundEligible() {
				t.Fatal("a mutable reference makes the round carry outside content")
			}
			plain := task
			plain.PromptSelections = false
			if !plain.ownerRoundEligible() {
				t.Fatal("a literal prompt alone is clean-round eligible")
			}
		})
	}
}

func TestTaskPromptKeepsSelectionsBeforeScheduleHeader(t *testing.T) {
	block := `<persona-context kind="skill" ref="selected">Review</persona-context>`
	got := TaskPrompt(Task{Title: "Review", PromptSelections: true, Prompt: block + "\n\nCheck files", Repeat: RepeatInterval, EveryMinutes: 30}, time.Now(), time.Now(), time.UTC, false, false, false)
	refs, err := assistantskills.References(got)
	if err != nil || len(refs) != 1 || refs[0] != "selected" || !strings.Contains(got, "Check files") {
		t.Fatalf("lost selection: %s %v", got, err)
	}
}
