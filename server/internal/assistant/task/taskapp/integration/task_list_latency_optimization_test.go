package integration_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// TestTaskListInMemoryStatusUpdatePagination304AndPermissions runs without Postgres so every targeted
// -race run verifies immediate status visibility on page 1, pinned continuation pagination, 304 revision
// stability, permission isolation, and concurrent read/write safety end-to-end over Service.ServeHTTP.
func TestTaskListInMemoryStatusUpdatePagination304AndPermissions(t *testing.T) {
	svc := newService(assistant.Options{Hub: cardsNode{}, Logf: func(string, ...any) {}})
	do := func(method, target, body, role, inm string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		if role != "" {
			req.Header.Set(w.RoleHeader, role)
		}
		if inm != "" {
			req.Header.Set("If-None-Match", inm)
		}
		res := httptest.NewRecorder()
		svc.ServeHTTP(res, req)
		return res
	}

	var ids []string
	for i := range 4 {
		res := do(http.MethodPost, "/api/v1/todos", fmt.Sprintf(`{"title":"Synthetic task %d"}`, i), "full", "")
		if res.Code != http.StatusOK && res.Code != http.StatusCreated {
			t.Fatalf("create todo %d: %d %s", i, res.Code, res.Body)
		}
		var created struct {
			Todo struct {
				ID string `json:"id"`
			} `json:"todo"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &created); err != nil || created.Todo.ID == "" {
			t.Fatalf("decode created todo %d: %v %s", i, err, res.Body)
		}
		ids = append(ids, created.Todo.ID)
	}

	// Page 1 returns a stable non-empty revision, ETag, and opaque cursor snapshot token.
	p1Res := do(http.MethodGet, "/api/v1/tasks?include=owner_rows&limit=2", "", "full", "")
	if p1Res.Code != http.StatusOK {
		t.Fatalf("page 1: %d %s", p1Res.Code, p1Res.Body)
	}
	rev1 := p1Res.Header().Get(w.TaskRevisionHeader)
	etag1 := p1Res.Header().Get("ETag")
	if rev1 == "" || etag1 == "" {
		t.Fatalf("page 1 missing validator headers: rev=%q etag=%q", rev1, etag1)
	}
	var p1 w.TaskList
	if err := json.Unmarshal(p1Res.Body.Bytes(), &p1); err != nil {
		t.Fatal(err)
	}
	if len(p1.Tasks) != 2 || p1.NextCursor == "" || w.CursorSnapshotToken(p1.NextCursor) == "" {
		t.Fatalf("page 1 unexpected pagination: len=%d cursor=%q", len(p1.Tasks), p1.NextCursor)
	}

	// Unchanged content returns 304 Not Modified with the exact same stable non-empty revision.
	res304 := do(http.MethodGet, "/api/v1/tasks?include=owner_rows&limit=2", "", "full", etag1)
	if res304.Code != http.StatusNotModified || res304.Header().Get(w.TaskRevisionHeader) != rev1 {
		t.Fatalf("304 check: code=%d rev=%q want %q", res304.Code, res304.Header().Get(w.TaskRevisionHeader), rev1)
	}

	// Mutate a task status (close the first task).
	targetID := p1.Tasks[0].ID.String()
	patchRes := do(http.MethodPatch, "/api/v1/todos/"+targetID, `{"done":true}`, "full", "")
	if patchRes.Code != http.StatusOK {
		t.Fatalf("close task %s: %d %s", targetID, patchRes.Code, patchRes.Body)
	}

	// Continuation page 2 with page 1's cursor hits the pinned 30s snapshot (still shows page 1's snapshot counts/rev).
	p2Res := do(http.MethodGet, "/api/v1/tasks?include=owner_rows&limit=2&cursor="+url.QueryEscape(p1.NextCursor.String()), "", "full", "")
	if p2Res.Code != http.StatusOK {
		t.Fatalf("page 2: %d %s", p2Res.Code, p2Res.Body)
	}
	var p2 w.TaskList
	if err := json.Unmarshal(p2Res.Body.Bytes(), &p2); err != nil {
		t.Fatal(err)
	}
	if len(p2.Tasks) != 2 || p2.Counts != p1.Counts || p2Res.Header().Get(w.TaskRevisionHeader) != rev1 {
		t.Fatalf("page 2 did not serve pinned snapshot: len=%d counts=%+v want %+v rev=%q want %q",
			len(p2.Tasks), p2.Counts, p1.Counts, p2Res.Header().Get(w.TaskRevisionHeader), rev1)
	}

	// Reopening page 1 (no cursor) IMMEDIATELY shows the newly closed task state.
	freshRes := do(http.MethodGet, "/api/v1/tasks?include=owner_rows&limit=10", "", "full", "")
	if freshRes.Code != http.StatusOK {
		t.Fatalf("fresh page 1: %d %s", freshRes.Code, freshRes.Body)
	}
	var fresh w.TaskList
	if err := json.Unmarshal(freshRes.Body.Bytes(), &fresh); err != nil {
		t.Fatal(err)
	}
	if fresh.Counts.Closed != 1 || fresh.Counts.Open != 3 {
		t.Fatalf("reopened list did not reflect status change immediately: counts=%+v", fresh.Counts)
	}
	closedIdx := slices.IndexFunc(fresh.Tasks, func(row w.TaskSummary) bool { return row.ID.String() == targetID })
	if closedIdx < 0 || fresh.Tasks[closedIdx].Phase != w.CoreTaskPhaseDone {
		t.Fatalf("reopened list missing closed phase for %s: %+v", targetID, fresh.Tasks)
	}
	if freshRev := freshRes.Header().Get(w.TaskRevisionHeader); freshRev == "" || freshRev == rev1 {
		t.Fatalf("reopened list revision = %q, want non-empty and distinct from %q", freshRev, rev1)
	}

	// Permission isolation: non-full roles never pin snapshot tokens into their cursors or reuse owner snapshots.
	for _, role := range []string{"readonly", "answer"} {
		ro1 := do(http.MethodGet, "/api/v1/tasks?include=owner_rows&limit=2", "", role, "")
		if ro1.Code != http.StatusOK {
			t.Fatalf("%s page 1: %d %s", role, ro1.Code, ro1.Body)
		}
		var roList w.TaskList
		if err := json.Unmarshal(ro1.Body.Bytes(), &roList); err != nil {
			t.Fatal(err)
		}
		if tok := w.CursorSnapshotToken(roList.NextCursor); tok != "" {
			t.Fatalf("%s unexpectedly received pinned snapshot token %q", role, tok)
		}
		// Even when passing the owner's pinned cursor token, non-full roles read live state (1 closed, 3 open), not the stale owner snapshot.
		ro2 := do(http.MethodGet, "/api/v1/tasks?include=owner_rows&limit=2&cursor="+url.QueryEscape(p1.NextCursor.String()), "", role, "")
		if ro2.Code != http.StatusOK {
			t.Fatalf("%s page 2 with owner cursor: %d %s", role, ro2.Code, ro2.Body)
		}
		var roList2 w.TaskList
		if err := json.Unmarshal(ro2.Body.Bytes(), &roList2); err != nil {
			t.Fatal(err)
		}
		if roList2.Counts.Closed != 1 {
			t.Fatalf("%s reused owner pinned snapshot counts=%+v, want live closed=1", role, roList2.Counts)
		}
	}

	// Concurrent -race stress across page-1 reads, continuation cursor reads, and task updates.
	var wg sync.WaitGroup
	for g := range 6 {
		wg.Go(func() {
			for i := range 15 {
				_ = do(http.MethodGet, "/api/v1/tasks?include=owner_rows&limit=2", "", "full", "")
				_ = do(http.MethodGet, "/api/v1/tasks?include=owner_rows&limit=2&cursor="+url.QueryEscape(p1.NextCursor.String()), "", "full", "")
				if g == 0 {
					_ = do(http.MethodPatch, "/api/v1/todos/"+ids[1], fmt.Sprintf(`{"title":"Concurrent edit %d"}`, i), "full", "")
				}
			}
		})
	}
	wg.Wait()
}

// TestTaskListColdClosedSkipsDetailsAndSearchRecallsColdNotes verifies against Postgres that non-search
// /api/v1/tasks reads never touch TodoDetailsByID for cold closed rows, produce equivalent TaskSummary
// output, and still recall cold closed tasks by notes when ?q= is supplied.
func TestTaskListColdClosedSkipsDetailsAndSearchRecallsColdNotes(t *testing.T) {
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	database, err := db.Open(ctx, dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	if err := database.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}
	store := repositorystore.New(database)
	if err := store.PutSetting(ctx, "assistant", map[string]any{"tasks_kernel": true}); err != nil {
		t.Fatal(err)
	}

	at := time.Now().UTC().Add(-30 * 24 * time.Hour).Truncate(time.Microsecond)
	doneAt := at.Add(time.Hour)
	// Seed open, cold done, cold cancelled, and cold done_when-only (empty supervisor) rows.
	rows := []struct {
		row        db.TodoRow
		supervisor string
		doneWhen   []string
		state      string
		reviews    string
	}{
		{
			row:        db.TodoRow{ID: "todo_open_1", Title: "Active work", Notes: "active notes", ItemType: db.ItemTypeTask, CreatedAt: at, UpdatedAt: at},
			supervisor: "dir_example", doneWhen: []string{"Ships cleanly"}, reviews: `[]`,
		},
		{
			row:        db.TodoRow{ID: "todo_cold_done", Title: "Historical ship", Notes: "contains unique_cold_needle_alpha in notes", ItemType: db.ItemTypeTask, CreatedAt: at, UpdatedAt: doneAt, DoneAt: &doneAt, DoneBy: db.DoneByReview},
			supervisor: "dir_example", doneWhen: []string{"Verified"}, state: "accepted",
			reviews: fmt.Sprintf(`[{"at":%q,"verdict":"accepted","round":1,"note":"accepted cleanly"}]`, doneAt.Format(time.RFC3339Nano)),
		},
		{
			row:        db.TodoRow{ID: "todo_cold_cancel", Title: "Historical cancelled", Notes: "cancelled cold note", ItemType: db.ItemTypeTask, CreatedAt: at, UpdatedAt: doneAt, DoneAt: &doneAt, DoneBy: db.DoneByReview},
			supervisor: "dir_example", doneWhen: []string{"Cancelled"}, state: "cancelled",
			reviews: fmt.Sprintf(`[{"at":%q,"verdict":"cancelled","round":1,"note":"superseded by plan"}]`, doneAt.Format(time.RFC3339Nano)),
		},
		{
			row:      db.TodoRow{ID: "todo_cold_criteria", Title: "Criteria only closed", Notes: "criteria cold note", CreatedAt: at, UpdatedAt: doneAt, DoneAt: &doneAt, DoneBy: db.DoneByReview},
			doneWhen: []string{"Must pass check"}, state: "accepted",
			reviews: fmt.Sprintf(`[{"at":%q,"verdict":"accepted","round":1,"note":"ok"}]`, doneAt.Format(time.RFC3339Nano)),
		},
	}
	for _, r := range rows {
		if err := database.CreateTodo(ctx, r.row); err != nil {
			t.Fatal(err)
		}
		if err := database.PutTodoSupervision(ctx, db.TodoSupervisionRow{
			TodoID: r.row.ID, Supervisor: r.supervisor, DoneWhen: r.doneWhen, State: r.state,
			Reviews: json.RawMessage(r.reviews), UpdatedAt: doneAt,
		}); err != nil {
			t.Fatal(err)
		}
	}

	var detailCalls atomic.Int32
	svc := newService(assistant.Options{
		Hub: &inboxHub{},
		Store: func() assistant.Store {
			return detailReads{Store: store, read: func([]string) { detailCalls.Add(1) }}
		},
		Logf: func(string, ...any) {},
	})
	do := asRole(svc)

	// Non-search /api/v1/tasks must skip TodoDetailsByID completely.
	res := do(http.MethodGet, "/api/v1/tasks?include=owner_rows&limit=200", "", "full")
	if res.Code != http.StatusOK {
		t.Fatalf("non-search list: %d %s", res.Code, res.Body)
	}
	if calls := detailCalls.Load(); calls != 0 {
		t.Fatalf("non-search /api/v1/tasks called TodoDetailsByID %d times, want 0", calls)
	}
	var list w.TaskList
	if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Counts.Open != 1 || list.Counts.Closed != 3 || len(list.Tasks) != 4 {
		t.Fatalf("unexpected counts/tasks without cold detail read: counts=%+v len=%d", list.Counts, len(list.Tasks))
	}
	phases := map[string]w.CoreTaskPhase{}
	for _, task := range list.Tasks {
		phases[task.ID.String()] = task.Phase
	}
	if phases["todo_cold_done"] != w.CoreTaskPhaseDone || phases["todo_cold_cancel"] != w.CoreTaskPhaseCancelled || phases["todo_cold_criteria"] != w.CoreTaskPhaseDone {
		t.Fatalf("cold closed phases mismatch: %+v", phases)
	}

	// Search with ?q= hydrates cold details on demand and finds the cold note match.
	searchRes := do(http.MethodGet, "/api/v1/tasks?include=owner_rows&limit=200&q=unique_cold_needle_alpha", "", "full")
	if searchRes.Code != http.StatusOK {
		t.Fatalf("search list: %d %s", searchRes.Code, searchRes.Body)
	}
	if detailCalls.Load() == 0 {
		t.Fatal("search with ?q= did not hydrate cold details from TodoDetailsByID")
	}
	var searchList w.TaskList
	if err := json.Unmarshal(searchRes.Body.Bytes(), &searchList); err != nil {
		t.Fatal(err)
	}
	if len(searchList.Tasks) != 1 || searchList.Tasks[0].ID != "todo_cold_done" {
		t.Fatalf("search missed cold closed note match: %+v", searchList.Tasks)
	}
}

// TestTaskListCursorSnapshotZeroVersionReadsOnContinuation verifies against Postgres that continuation
// pages served from a 30s cursor snapshot perform zero TodoListSourceVersion reads while fresh page-1
// reads immediately pick up committed writes.
func TestTaskListCursorSnapshotZeroVersionReadsOnContinuation(t *testing.T) {
	r := newListReader(t, 2, 3)
	res1 := r.do(http.MethodGet, "/api/v1/tasks?include=owner_rows&limit=2", "", "full")
	if res1.Code != http.StatusOK {
		t.Fatalf("page 1: %d %s", res1.Code, res1.Body)
	}
	var p1 w.TaskList
	if err := json.Unmarshal(res1.Body.Bytes(), &p1); err != nil || p1.NextCursor == "" {
		t.Fatalf("page 1 decode: %v cursor=%q", err, p1.NextCursor)
	}
	r.retitle(t, "Updated between pages")
	r.store.n.Store(0)
	res2 := r.do(http.MethodGet, "/api/v1/tasks?include=owner_rows&limit=2&cursor="+url.QueryEscape(p1.NextCursor.String()), "", "full")
	if res2.Code != http.StatusOK {
		t.Fatalf("page 2: %d %s", res2.Code, res2.Body)
	}
	if reads := r.store.n.Load(); reads != 0 {
		t.Fatalf("continuation page hit TodoListSourceVersion %d times, want 0", reads)
	}
}
