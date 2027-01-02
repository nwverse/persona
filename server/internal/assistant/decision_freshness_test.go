package assistant

import (
	"testing"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestTodoDecisionWaitingSince(t *testing.T) {
	asked := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	reviewed := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	created := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	if at, ok := todoDecisionWaitingSince(listedTodo{Todo: todobook.Todo{ID: "todo_ask_1"}, Ask: &todoAsk{TodoDecisionAsk: assistantwire.TodoDecisionAsk{AskedAt: asked}}}); !ok || !at.Equal(asked) {
		t.Fatalf("ask waitingSince = %v, %v", at, ok)
	}
	if at, ok := todoDecisionWaitingSince(listedTodo{Todo: todobook.Todo{Supervision: &todobook.Supervision{Reviews: []todobook.TaskReview{{At: reviewed}}}}}); !ok || !at.Equal(reviewed) {
		t.Fatalf("review waitingSince = %v, %v", at, ok)
	}
	if at, ok := todoDecisionWaitingSince(listedTodo{Todo: todobook.Todo{ID: "todo_ask_x", CreatedAt: created}}); !ok || !at.Equal(created) {
		t.Fatalf("ask todo waitingSince = %v, %v", at, ok)
	}
	if _, ok := todoDecisionWaitingSince(listedTodo{Todo: todobook.Todo{ID: "todo_plain", CreatedAt: created}}); ok {
		t.Fatal("plain todo is not an owner decision")
	}
}
