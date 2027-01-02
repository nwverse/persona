package routes

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// pagedSnapshot is a snapshot of n working tasks: more than one page, so a read pins it for its next_cursor.
func pagedSnapshot(n int) ListSnapshot {
	ids := make([]int, n)
	for i := range ids {
		ids[i] = i
	}
	return BuildSnapshot(ids, `W/"tr-pages"`, true, true, false, nil,
		func(i int) (assistantwire.TaskSummary, string, string) {
			title := fmt.Sprintf("task %04d", i)
			return assistantwire.TaskSummary{ID: assistantwire.TaskID(fmt.Sprintf("todo_%04d", i)), Manager: assistantwire.AssistantID,
				Title: assistantwire.TaskTitle(title), Phase: assistantwire.CoreTaskPhaseWorking}, title, "notes"
		},
		func(c *assistantwire.TaskListCounts, _ assistantwire.CoreTaskPhase) { c.Open++ },
		func(int) (any, any) { return nil, nil })
}

// The page of an unchanged list keeps its bytes, so its ETag, when the cursor snapshot it pinned for next_cursor
// expired and a rebuilt snapshot of the same content is pinned again (#53238). Before, the re-pin minted a new token
// and the app downloaded the same list again with a new ETag. The expired token still serves no continuation.
func TestListPageBytesSurviveCursorPinExpiry(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	source := todolist.NewSource(&stubValidatorStore{ver: "1"}, false, func() time.Time { return now },
		func() todolist.Version { return todolist.NewVersion(1, 1, 1, "") })
	var cache todolist.Projection[ListSnapshot]
	ctx := i18n.With(t.Context(), i18n.En)
	page, err := assistantwire.ReadTaskPage(url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	read := func() *httptest.ResponseRecorder {
		t.Helper()
		snap, pinned, pin, err := ReadListSnapshot(ctx, page, true, &cache, source, func(context.Context) (ListSnapshot, error) {
			return pagedSnapshot(120), nil // a fresh build of the same content
		})
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		ServeListPageTagged(w, httptest.NewRequest(http.MethodGet, "/api/v1/tasks", nil), page, snap, pinned, pin)
		return w
	}
	first := read()
	var body struct {
		NextCursor assistantwire.TaskPageCursor `json:"next_cursor"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &body); err != nil || body.NextCursor == "" {
		t.Fatalf("first page has no next_cursor (%v)", err)
	}
	token := assistantwire.CursorSnapshotToken(body.NextCursor)
	now = now.Add(todolist.CursorSnapshotTTL + time.Second)
	if _, ok := cache.ReadCursor(ctx, source, token, page.BaseCacheKey(), nil); ok {
		t.Fatal("an expired pin served a continuation")
	}
	for i := range 3 {
		again := read()
		if again.Body.String() != first.Body.String() || again.Header().Get("ETag") != first.Header().Get("ETag") {
			t.Fatalf("read %d after the pin expired: ETag %q, want %q", i, again.Header().Get("ETag"), first.Header().Get("ETag"))
		}
		now = now.Add(todolist.CursorSnapshotTTL + time.Second)
	}
}
