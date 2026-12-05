package askround_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/prompts"
)

func answerGolden(t *testing.T, name, got string) {
	t.Helper()
	want, err := os.ReadFile(filepath.Join("..", "testdata", "prompts", name+".golden"))
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("%s differs\n--- got ---\n%s\n--- want ---\n%s", name, got, want)
	}
}

func TestRenderAnswerGoldens(t *testing.T) {
	at := time.Date(2026, 11, 8, 15, 4, 0, 0, time.UTC)
	answerGolden(t, "ask_todo.tool_result", prompts.RenderQuestionMovedToTodo(prompts.QuestionMovedToTodo{
		TodoID: "todo_ask_0a1b2c", Title: "Merge the release PR now?",
	}))
	answerGolden(t, "assistant_snapshot.asked", prompts.RenderSnapshot(prompts.Snapshot{Now: at, Zone: "UTC",
		Asked: []prompts.SnapshotAsked{{TodoID: "todo_ask_0a1b2c", Question: "Merge the release PR now?", At: at.Add(-3 * time.Hour)}}}))
	answerGolden(t, "ask_todo.tool_result_default_later", prompts.RenderQuestionMovedToTodo(prompts.QuestionMovedToTodo{
		TodoID: "todo_ask_0a1b2c", Title: "Merge the release PR now?", DefaultAt: "11-08 21:04",
	}))
	answerGolden(t, "ask_todo.tool_result_overdue", prompts.RenderQuestionMovedToTodo(prompts.QuestionMovedToTodo{
		TodoID: "todo_ask_0a1b2c", Title: "Merge the release PR now?", Overdue: true,
	}))
	answerGolden(t, "ask_todo.tool_result_defaulted", prompts.RenderQuestionDefaulted(prompts.QuestionDefaulted{
		Deadline: "11-08 16:04", TodoID: "todo_ask_0a1b2c",
		Choices: []prompts.AskTodoChoice{{Question: "Merge the release PR now?", Choice: "Merge"}},
	}))
	plain := func(s string) string { return s }
	question := "Merge the release PR now?"
	answerGolden(t, "ask_todo.answer_manual", askround.RenderAnswer(prompts.AskTodoAnswer{
		When: at.Format("01-02 15:04"), TodoID: "todo_ask_0a1b2c",
	}, []string{question}, []prompts.AskTodoChoice{{Question: question, Choice: "Merge", Reason: "CI is green"}}, plain))
	answerGolden(t, "ask_todo.answer_thread", askround.RenderAnswer(prompts.AskTodoAnswer{
		When: at.Format("01-02 15:04"), TodoID: "todo_ask_0a1b2c", Thread: true, Several: true,
	}, []string{question, "Tag it?"}, []prompts.AskTodoChoice{{Choice: "Merge it, no tag"}}, plain))
	answerGolden(t, "ask_todo.dropped", askround.RenderAnswer(prompts.AskTodoAnswer{
		When: at.Format("01-02 15:04"), TodoID: "todo_ask_0a1b2c", Dropped: true,
	}, []string{question}, nil, plain))
	answerGolden(t, "ask_todo.answer_default", askround.RenderAnswer(prompts.AskTodoAnswer{
		When: at.Format("01-02 15:04"), TodoID: "todo_ask_0a1b2c", Defaulted: true, Deadline: at.Add(6 * time.Hour).Format("01-02 15:04"),
	}, []string{question}, []prompts.AskTodoChoice{{Question: question, Choice: "Merge"}}, plain))
}
