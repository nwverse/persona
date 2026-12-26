package projection_test

import (
	"testing"
	"time"

	task "github.com/nwverse/persona/server/internal/assistant/task/projection"
	todo "github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestTodoWindowViewDigests(t *testing.T) {
	facts := []todo.Facts{{ID: "live"}, {ID: "past"}, {ID: "prior"}}
	views := make([]assistantwire.TodoSummary, len(facts))
	historical := func(i int) bool { return i != 0 }
	cache := make([][32]byte, len(facts))
	type row struct {
		class todo.Class
		fp    [32]byte
	}
	project := func() map[string]row {
		rows, _ := task.ClassifyViews(facts, views, true, func(i int) (assistantwire.TaskSummary, bool, time.Time, *[32]byte) {
			return assistantwire.TaskSummary{Title: assistantwire.TaskTitle(facts[i].ID)}, true, time.Time{}, &cache[i]
		}, historical, func(class todo.Class, fp [32]byte, _ time.Time) row { return row{class, fp} })
		return rows
	}
	first := project()
	if len(first) != 2 || first[""].fp == ([32]byte{}) {
		t.Fatal("retained per-task history keys")
	}
	if first[""].fp != task.HistoryFingerprint([][32]byte{cache[2], cache[1]}) {
		t.Fatal("order changed the task revision")
	}
	if v := task.SnapshotClasses(facts, views, historical); len(v) != 2 {
		t.Fatal("retained historical classes")
	}
	facts[2].ID = "changed"
	second := project()
	if first[""].fp == second[""].fp || first[""].class == second[""].class {
		t.Fatal("history change did not invalidate both revisions")
	}
}
