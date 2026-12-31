package federation_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/federation"
)

func TestFederationListPreservesSingleManagerCursorSnapshot(t *testing.T) {
	base := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	page, err := assistantwire.ReadTaskPage(url.Values{"limit": {"1"}})
	if err != nil {
		t.Fatal(err)
	}
	mgrTasks := []assistantwire.TaskSummary{
		{ID: "t1", Manager: assistantwire.AssistantID, Phase: assistantwire.CoreTaskPhaseDone, UpdatedAt: base.Add(time.Minute)},
		{ID: "t2", Manager: assistantwire.AssistantID, Phase: assistantwire.CoreTaskPhaseDone, UpdatedAt: base},
	}
	sliced, mgrCursor := page.WithSnapshot("mgr-snap-1").Slice(mgrTasks, false)
	payload, _ := json.Marshal(assistantwire.WaitingCardList{
		TaskList: assistantwire.TaskList{Tasks: sliced, Counts: assistantwire.TaskListCounts{Closed: 2}, NextCursor: mgrCursor},
	})
	reader := func(id assistantwire.TaskManagerID) federation.Reader {
		return func(context.Context) (assistantwire.TaskManagerID, assistantwire.HTTPResponse) {
			return id, assistantwire.HTTPResponse{
				Status: http.StatusOK,
				Header: http.Header{
					assistantwire.TaskRevisionHeader:   {`W/"rev-` + id.String() + `"`},
					assistantwire.TaskCloseGuardHeader: {"1"},
				},
				Body: payload,
			}
		}
	}

	// Single manager: opaque snapshot token passes through untouched.
	rec := httptest.NewRecorder()
	federation.List(rec, httptest.NewRequest(http.MethodGet, "/api/v1/tasks?limit=1", nil), page, []federation.Reader{reader(assistantwire.AssistantID)})
	var single assistantwire.TaskList
	if err := json.Unmarshal(rec.Body.Bytes(), &single); err != nil {
		t.Fatal(err)
	}
	if got := assistantwire.CursorSnapshotToken(single.NextCursor); got != "mgr-snap-1" {
		t.Fatalf("single-manager federation dropped snapshot token: got %q, want mgr-snap-1", got)
	}

	// Multi-manager: snapshot token is not leaked across distinct managers.
	recMulti := httptest.NewRecorder()
	federation.List(recMulti, httptest.NewRequest(http.MethodGet, "/api/v1/tasks?limit=1", nil), page, []federation.Reader{
		reader("mgr-a"), reader("mgr-b"),
	})
	var multi assistantwire.TaskList
	if err := json.Unmarshal(recMulti.Body.Bytes(), &multi); err != nil {
		t.Fatal(err)
	}
	if got := assistantwire.CursorSnapshotToken(multi.NextCursor); got != "" {
		t.Fatalf("multi-manager federation leaked snapshot token %q", got)
	}
}
