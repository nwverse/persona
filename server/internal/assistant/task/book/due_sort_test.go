package book

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// The tools list open to-dos first, then by due moment (a due day counts to its end), those without one last,
// higher priority first among equals.
func TestSortTodosByDue(t *testing.T) {
	loc := time.UTC
	at := func(h int) *time.Time { v := time.Date(2026, 11, 10, h, 0, 0, 0, loc); return &v }
	done := at(1)
	list := []Todo{
		{ID: "none_low", Priority: db.PriorityLow},
		{ID: "none_high", Priority: db.PriorityHigh},
		{ID: "day10", DueDate: "2026-11-10"},
		{ID: "at9", DueAt: at(9)},
		{ID: "done_at8", DueAt: at(8), DoneAt: done},
		{ID: "at23", DueAt: at(23)},
	}
	SortByDue(list, loc, false)
	var got []string
	for _, t := range list {
		got = append(got, t.ID)
	}
	if want := "at9 at23 day10 none_high none_low done_at8"; strings.Join(got, " ") != want {
		t.Fatalf("order %v, want %s", got, want)
	}
}
