package readmodel

import (
	"encoding/json"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Reads of the to-dos (#14506, #15683): a list can grow past what one HTTP response can carry (some clients refuse a
// body over 4 MiB whole), and closed history grows without bound. GET /api/v1/todos without parameters keeps the
// complete answer; ?closed_limit=N opts into every open to-do plus N closed ones, with the counts and revision header
// of the whole list. With ?limit or ?cursor it answers one page of the whole list and says how to read the next one.
//
// The order is the list's own (created_at descending, ties by id ascending). The cursor is the last row's key, not an
// offset: a row inserted or removed between two reads cannot make a page skip or repeat one. It never expires; a
// cursor whose row was deleted still names the place after it. A page holds at most todolist.PageLimitMax rows and
// stops before pageBudgetBytes, so a normal page stays well under 4 MiB. One row larger than the budget is answered
// alone and flagged oversized rather than cut or skipped. The budget counts the selected representation (#22313).

// pageBudgetBytes is how many bytes of rows a page holds.
const pageBudgetBytes = 3 << 20 // leaves room for the counts and the JSON envelope under 4 MiB

// Page is GET /api/v1/todos's answer with ?limit or ?cursor: the page, the list's counts, and how to continue.
// HasMore is always present in this mode; NextCursor only while HasMore. Oversized marks a page holding one row that
// alone is larger than pageBudgetBytes: it is complete, never truncated. Todos keeps each row's already-encoded
// bytes from the byte-budget pass, so writing the answer does not marshal every row a second time; the bytes are
// exactly what marshalling the rows inside this envelope would have produced.
type Page = page

type page struct {
	Todos          []json.RawMessage                 `json:"todos"`
	Counts         assistantwire.TodoCounts          `json:"counts"`
	SharedBlockers []assistantwire.TodoSharedBlocker `json:"shared_blockers,omitempty"`
	assistantwire.TodoPageMetadata
}

// PageOf cuts one page of list, which is already in the list's order, after the row after names (nil: from the
// start). p is the projection of the whole visible list, which the counts describe. A first row larger than the
// budget is the page's only row and is flagged oversized: the row is never cut to fit and the next page still follows.
func PageOf(list []ListedTodo, p TodoProjection, shared []assistantwire.TodoSharedBlocker, limit int, after *todolist.Cursor, fields string) Page {
	start := 0
	if after != nil {
		start = sort.Search(len(list), func(i int) bool { return todolist.AfterCursor(list[i].CreatedAt, list[i].ID, *after) })
	}
	rows, last, more, oversized := todolist.EncodePage(list, limit, start, pageBudgetBytes, func(row ListedTodo) ([]byte, error) {
		return json.Marshal(row.as(fields))
	})
	out := Page{Todos: rows, Counts: p.Counts(), SharedBlockers: shared,
		TodoPageMetadata: assistantwire.TodoPageMetadata{HasMore: more, Oversized: oversized}}
	if more {
		out.NextCursor = cursorAfter(&list[last])
	}
	return out
}

// Bounded answers an opt-in bounded list: every open to-do plus the first closedLimit closed ones in the list's
// created_at order. Rows keep that order; a failed start is open. The returned cursor starts immediately after the
// oldest row kept, so the existing pagination reaches every closed row left out. Pagination does not call this: its
// cursors walk the whole list.
func Bounded(list []ListedTodo, closedLimit int) (rows []ListedTodo, next string, more bool) {
	rows, boundary, more := todolist.LimitClosed(list, closedLimit, func(row ListedTodo) bool { return row.ClosedForGood() })
	if more {
		next = cursorAfter(&boundary)
	}
	return rows, next, more
}

func cursorAfter(row *listedTodo) string {
	return todolist.EncodePageCursor(row.CreatedAt.UTC().Format(time.RFC3339Nano), row.ID)
}
