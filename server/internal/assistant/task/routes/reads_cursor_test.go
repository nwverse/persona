package routes_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/routes"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestServeListPageWithPinAnd304Stability(t *testing.T) {
	const rev = `W/"tr-task-v1-stable-test-rev"`
	snap := routes.NewListSnapshot(3, rev)
	snap.SetHasCards(false)
	base := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	for i := range 3 {
		snap.Add(assistantwire.TaskSummary{
			ID:        assistantwire.TaskID("task_" + string(rune('a'+i))),
			Manager:   assistantwire.AssistantID,
			Title:     assistantwire.TaskTitle("Task"),
			Phase:     assistantwire.CoreTaskPhaseDone,
			UpdatedAt: base.Add(time.Duration(i) * time.Minute),
		}, "Task", "", taskview.Count)
	}
	if snap.HasCards() || snap.SizeBytes() <= 0 || snap.DedupKey() != rev {
		t.Fatalf("unexpected snapshot metadata: hasCards=%v size=%d dedup=%q", snap.HasCards(), snap.SizeBytes(), snap.DedupKey())
	}

	page1, err := assistantwire.ReadTaskPage(url.Values{"limit": {"1"}})
	if err != nil {
		t.Fatal(err)
	}
	pins := 0
	rec1 := httptest.NewRecorder()
	req1 := httptest.NewRequest(http.MethodGet, "/api/v1/tasks?limit=1", nil)
	routes.ServeListPageWithPin(rec1, req1, page1, snap, "", func(routes.ListSnapshot) string {
		pins++
		return "opaque1234"
	})
	if rec1.Code != http.StatusOK || pins != 1 {
		t.Fatalf("page 1: code=%d pins=%d", rec1.Code, pins)
	}
	if got := rec1.Header().Get(assistantwire.TaskRevisionHeader); got != rev {
		t.Fatalf("page 1 revision = %q, want %q", got, rev)
	}
	etag := rec1.Header().Get("ETag")
	var body1 assistantwire.TaskList
	if err := json.Unmarshal(rec1.Body.Bytes(), &body1); err != nil {
		t.Fatal(err)
	}
	if gotTok := assistantwire.CursorSnapshotToken(body1.NextCursor); gotTok != "opaque1234" {
		t.Fatalf("page 1 cursor snapshot = %q, want opaque1234", gotTok)
	}

	// Unchanged content returns 304 Not Modified with the same stable non-empty revision.
	rec304 := httptest.NewRecorder()
	req304 := httptest.NewRequest(http.MethodGet, "/api/v1/tasks?limit=1", nil)
	req304.Header.Set("If-None-Match", etag)
	routes.ServeListPageWithPin(rec304, req304, page1, snap, "opaque1234", nil)
	if rec304.Code != http.StatusNotModified || rec304.Header().Get(assistantwire.TaskRevisionHeader) != rev {
		t.Fatalf("304 check: code=%d rev=%q", rec304.Code, rec304.Header().Get(assistantwire.TaskRevisionHeader))
	}

	// Continuation page propagates pinnedToken without invoking pin again.
	page2, err := assistantwire.ReadTaskPage(url.Values{"limit": {"1"}, "cursor": {body1.NextCursor.String()}})
	if err != nil {
		t.Fatal(err)
	}
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/tasks?limit=1", nil)
	routes.ServeListPageWithPin(rec2, req2, page2, snap, "opaque1234", func(routes.ListSnapshot) string {
		t.Fatal("continuation page should not re-pin")
		return ""
	})
	var body2 assistantwire.TaskList
	if err := json.Unmarshal(rec2.Body.Bytes(), &body2); err != nil {
		t.Fatal(err)
	}
	if gotTok := assistantwire.CursorSnapshotToken(body2.NextCursor); gotTok != "opaque1234" {
		t.Fatalf("page 2 cursor snapshot = %q, want opaque1234", gotTok)
	}

	// Single-page read (no NextCursor) never invokes pin.
	pageAll, err := assistantwire.ReadTaskPage(url.Values{"limit": {"10"}})
	if err != nil {
		t.Fatal(err)
	}
	recAll := httptest.NewRecorder()
	routes.ServeListPageWithPin(recAll, httptest.NewRequest(http.MethodGet, "/api/v1/tasks?limit=10", nil), pageAll, snap, "", func(routes.ListSnapshot) string {
		t.Fatal("single-page read should not pin")
		return ""
	})
}

func TestBuildSnapshotDefersWaitingCardsUntilRequested(t *testing.T) {
	base := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	type row struct {
		summary assistantwire.TaskSummary
		title   string
	}
	rows := []row{
		{summary: assistantwire.TaskSummary{ID: "t_wait", Manager: assistantwire.AssistantID, Title: "Wait", Phase: assistantwire.CoreTaskPhaseNeedsYou, UpdatedAt: base.Add(time.Minute)}, title: "Wait"},
		{summary: assistantwire.TaskSummary{ID: "t_done", Manager: assistantwire.AssistantID, Title: "Done", Phase: assistantwire.CoreTaskPhaseDone, UpdatedAt: base}, title: "Done"},
	}
	cardBuilds := 0
	snap := routes.BuildSnapshot(rows, `W/"rev-lazy"`, true, true, false, nil,
		func(r row) (assistantwire.TaskSummary, string, string) { return r.summary, r.title, "" },
		taskview.Count,
		func(r row) (any, any) {
			cardBuilds++
			return map[string]any{"id": r.summary.ID}, map[string]any{"id": r.summary.ID}
		},
	)
	if cardBuilds != 0 {
		t.Fatalf("non-card build invoked buildCard %d times, want 0", cardBuilds)
	}

	// Non-card page read never invokes buildCard.
	plainPage, err := assistantwire.ReadTaskPage(url.Values{"limit": {"10"}})
	if err != nil {
		t.Fatal(err)
	}
	recPlain := httptest.NewRecorder()
	routes.ServeListPage(recPlain, httptest.NewRequest(http.MethodGet, "/api/v1/tasks?limit=10", nil), plainPage, snap)
	if cardBuilds != 0 {
		t.Fatalf("non-card ServeListPage invoked buildCard %d times, want 0", cardBuilds)
	}

	// First cards=waiting read materializes waiting cards once; second reuses cached cards.
	cardPage, err := assistantwire.ReadTaskPage(url.Values{"limit": {"10"}, "cards": {"waiting"}})
	if err != nil {
		t.Fatal(err)
	}
	for round := range 2 {
		rec := httptest.NewRecorder()
		routes.ServeListPage(rec, httptest.NewRequest(http.MethodGet, "/api/v1/tasks?limit=10&cards=waiting", nil), cardPage, snap)
		var out assistantwire.WaitingCardList
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Cards) != 1 || out.Cards[0].ID != "t_wait" || out.Cards[0].Version == "" {
			t.Fatalf("round %d unexpected cards: %+v", round, out.Cards)
		}
	}
	if cardBuilds != 1 {
		t.Fatalf("expected waiting card builder to run once lazily, got %d", cardBuilds)
	}
}
