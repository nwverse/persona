package assistant

import (
	"testing"
)

func TestTreeTodosCopyReviewHistoryOnce(t *testing.T) {
	if !isolated(t) {
		return
	}
	s := withKnowledge(&Service{})
	row := &Todo{ID: "task", Supervision: &Supervision{Reviews: make([]TaskReview, 24)}}
	for index := range row.Supervision.Reviews {
		row.Supervision.Reviews[index].Checks = []ReviewCheck{{Criterion: "Check the result", Met: true}}
	}
	s.todos.todos = map[string]*Todo{row.ID: row}
	snapshot := testing.AllocsPerRun(10, func() { copyTodoLocked(row) })
	tree := testing.AllocsPerRun(10, func() { s.treeTodos() })
	t.Logf("review history: one snapshot %.0f allocs, direction tree %.0f allocs", snapshot, tree)
	if tree > snapshot+12 {
		t.Fatalf("direction tree allocations exceed one review snapshot: %.0f vs %.0f", tree, snapshot)
	}
	shown := s.treeTodos()[0]
	if len(shown.Supervision.Reviews) != 24 || !shown.Supervision.Reviews[0].Checks[0].Met {
		t.Fatal("the direction tree lost review history")
	}
	shown.Supervision.Reviews[0].Checks[0].Met = false
	if !row.Supervision.Reviews[0].Checks[0].Met {
		t.Fatal("the tree's result aliases the stored review history")
	}
}
