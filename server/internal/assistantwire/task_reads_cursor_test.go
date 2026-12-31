package assistantwire_test

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestTaskPageCursorSnapshotAndSearchCacheKey(t *testing.T) {
	plain, err := assistantwire.ReadTaskPage(url.Values{"include": {"owner_rows"}})
	if err != nil {
		t.Fatal(err)
	}
	search, err := assistantwire.ReadTaskPage(url.Values{"include": {"owner_rows"}, "q": {"needle"}})
	if err != nil {
		t.Fatal(err)
	}
	if plain.HasSearch() || !search.HasSearch() {
		t.Fatalf("HasSearch mismatch: plain=%v search=%v", plain.HasSearch(), search.HasSearch())
	}
	activeSearch, err := assistantwire.ReadTaskPage(url.Values{"filter": {"active"}, "q": {"needle"}})
	if err != nil {
		t.Fatal(err)
	}
	if plain.NeedsColdDetails() || !search.NeedsColdDetails() || activeSearch.NeedsColdDetails() {
		t.Fatalf("NeedsColdDetails mismatch: plain=%v search=%v activeSearch=%v", plain.NeedsColdDetails(), search.NeedsColdDetails(), activeSearch.NeedsColdDetails())
	}
	if plain.CacheKey() == search.CacheKey() {
		t.Fatalf("search page must not share CacheKey with non-search page: both %q", plain.CacheKey())
	}

	base := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	rows := []assistantwire.TaskSummary{
		{ID: "t1", Manager: assistantwire.AssistantID, Phase: assistantwire.CoreTaskPhaseDone, UpdatedAt: base.Add(time.Minute)},
		{ID: "t2", Manager: assistantwire.AssistantID, Phase: assistantwire.CoreTaskPhaseDone, UpdatedAt: base},
	}
	page1, err := assistantwire.ReadTaskPage(url.Values{"include": {"owner_rows"}, "limit": {"1"}})
	if err != nil {
		t.Fatal(err)
	}
	_, cur := page1.Slice(rows, false)
	curWithSnap := assistantwire.AttachCursorSnapshot(cur, "snap-abc123")
	if got := assistantwire.CursorSnapshotToken(curWithSnap); got != "snap-abc123" {
		t.Fatalf("CursorSnapshotToken = %q, want snap-abc123", got)
	}
	page2, err := assistantwire.ReadTaskPage(url.Values{"include": {"owner_rows"}, "limit": {"1"}, "cursor": {curWithSnap.String()}})
	if err != nil {
		t.Fatalf("ReadTaskPage with snapshot cursor: %v", err)
	}
	if !page2.HasCursor() || page2.CursorSnapshot() != "snap-abc123" {
		t.Fatalf("page2 cursor snapshot = %q, want snap-abc123", page2.CursorSnapshot())
	}

	// Oversized snapshot field in cursor is rejected as invalid_task_cursor.
	badRaw, _ := json.Marshal(map[string]any{
		"updated_at": base,
		"manager":    assistantwire.AssistantID,
		"id":         "t1",
		"owner":      assistantwire.TaskIncludeOwnerRows,
		"snap":       strings.Repeat("x", 65),
	})
	badCursor := base64.RawURLEncoding.EncodeToString(badRaw)
	if _, err := assistantwire.ReadTaskPage(url.Values{"include": {"owner_rows"}, "cursor": {badCursor}}); err == nil {
		t.Fatal("expected oversized snapshot token in cursor to be rejected")
	}
}
