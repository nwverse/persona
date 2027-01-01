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
		rows, _, skipped := task.ClassifyViews(facts, views, true, func(i int) (assistantwire.TaskSummary, bool, time.Time, *[32]byte) {
			return assistantwire.TaskSummary{Title: assistantwire.TaskTitle(facts[i].ID)}, true, time.Time{}, &cache[i]
		}, historical, func(class todo.Class, fp [32]byte, _ time.Time) row { return row{class, fp} })
		if len(skipped) != 0 {
			t.Fatalf("full classify unexpectedly skipped historical rows: %v", skipped)
		}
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

func TestTodoWindowSourceCheckBoundary(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	earlier, later := now.Add(time.Hour), now.Add(2*time.Hour)
	facts := []todo.Facts{{ID: "check"}, {ID: "clock"}, {ID: "both"}, {ID: "past"}}
	views := []assistantwire.TodoSummary{{}, {NextChangeAt: earlier}, {NextChangeAt: later}, {}}
	deadlines := []time.Time{earlier, later, earlier, {}}
	var cache [4][32]byte
	classify := func(reason string) (map[string]todo.Class, map[string]time.Time) {
		rows, next, _ := task.ClassifyViews(facts, views, true, func(i int) (assistantwire.TaskSummary, bool, time.Time, *[32]byte) {
			return assistantwire.TaskSummary{FreshnessReason: reason}, true, deadlines[i], &cache[i]
		}, func(i int) bool { return i == 3 }, func(c todo.Class, _ [32]byte, _ time.Time) todo.Class { return c })
		return rows, next
	}
	before, next := classify("source_valid")
	after, _ := classify("source_check_due")
	if before["check"] == after["check"] {
		t.Fatal("source expiration did not trigger a refresh")
	}
	if _, kept := before["past"]; kept || len(next) != 3 {
		t.Fatal("stable history retained a live clock")
	}
	for _, id := range []string{"check", "clock", "both"} {
		if !next[id].Equal(earlier) {
			t.Fatalf("%s: next refresh was %v", id, next[id])
		}
	}
}

func TestClassifyViewsPartialSkipsHistoricalRows(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	wake := now.Add(time.Hour)
	facts := []todo.Facts{{ID: "active"}, {ID: "cold_1"}, {ID: "cold_2"}}
	views := []assistantwire.TodoSummary{{NextChangeAt: wake}, {}, {}}
	historical := func(i int) bool { return i != 0 }
	cache := make([][32]byte, len(facts))
	type row struct {
		class todo.Class
		fp    [32]byte
	}
	listed, next, skipped := task.ClassifyViews(facts, views, false, func(i int) (assistantwire.TaskSummary, bool, time.Time, *[32]byte) {
		return assistantwire.TaskSummary{Title: assistantwire.TaskTitle(facts[i].ID)}, true, time.Time{}, &cache[i]
	}, historical, func(class todo.Class, fp [32]byte, _ time.Time) row { return row{class, fp} })

	if len(listed) != 1 || listed["active"].fp == ([32]byte{}) {
		t.Fatalf("partial listed = %+v, want only active row", listed)
	}
	if _, dup := listed["cold_1"]; dup {
		t.Fatal("partial classify emitted per-ID historical row cold_1")
	}
	if _, folded := listed[""]; folded {
		t.Fatal("partial classify emitted folded history key")
	}
	if len(next) != 1 || !next["active"].Equal(wake) {
		t.Fatalf("partial next = %+v, want only active wake", next)
	}
	if len(skipped) != 2 || !skipped["cold_1"] || !skipped["cold_2"] {
		t.Fatalf("skippedHistorical = %+v, want {cold_1, cold_2}", skipped)
	}
}
