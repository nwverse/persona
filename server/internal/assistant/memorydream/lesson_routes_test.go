package memorydream

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

func appendTestLesson(t *testing.T, e *kb.Engine, slug, id, kind, text string, at time.Time) {
	t.Helper()
	stamp := at.UTC().Format(time.RFC3339Nano)
	if _, err := e.UpdateProjectLessons(slug, func(kb.ProjectLessons) ([]kb.ProjectMemoryRecord, error) {
		return []kb.ProjectMemoryRecord{{ID: id, Type: kb.ProjectMemoryLesson, Kind: kind, Conclusion: text, TodoID: "todo-old",
			Verification: kb.ProjectMemoryAccepted, RecordedAt: stamp, Seen: 1, FirstSeenAt: stamp, LastSeenAt: stamp, Sources: []string{"todo-old"}}}, nil
	}); err != nil {
		t.Fatal(err)
	}
}

// The project page's lessons: listed for the owner's apps only, corrected and deleted there. A correction keeps the
// lesson's count and sources and marks it edited; a deletion is not learned again; a stale page's change is refused
// with the lessons as they are now.
func TestProjectLessonRoutes(t *testing.T) {
	store, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &kb.Engine{Store: store}
	if err := store.PutProject(&kb.Project{Slug: "example-project", Name: "Example project", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	ServeProjectLessons(func(pattern string, handler http.HandlerFunc) { mux.HandleFunc(pattern, handler) }, func(http.ResponseWriter, *http.Request) *kb.Engine { return e }, func(context.Context) bool { return true }, func(id string) string {
		if id == "todo-old" {
			return "A completed task"
		}
		return ""
	})
	serveAs := func(role, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set(assistantwire.RoleHeader, role)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}
	serve := func(method, path, body string) *httptest.ResponseRecorder {
		return serveAs("full", method, path, body)
	}
	appendTestLesson(t, e, "example-project", "lesson-a", kb.LessonMissingContext, "Ask which account to use.", time.Now())
	appendTestLesson(t, e, "example-project", "lesson-b", kb.LessonWastedStep, "Skip the full rebuild.", time.Now().Add(-100*24*time.Hour))
	path := "/api/v1/kb/projects/" + "example-project" + "/lessons"
	if w := serveAs("read", http.MethodGet, path, ""); w.Code != http.StatusForbidden {
		t.Fatalf("a read-only device got %d", w.Code)
	}
	var view struct {
		Enabled bool         `json:"enabled"`
		Lessons []lessonView `json:"lessons"`
		Code    string       `json:"code"`
	}
	read := func(code int, method, path, body string) {
		t.Helper()
		w := serve(method, path, body)
		if w.Code != code {
			t.Fatalf("%s %s = %d %s, want %d", method, path, w.Code, w.Body, code)
		}
		view.Lessons, view.Code = nil, ""
		if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
			t.Fatalf("%s %s: %v: %s", method, path, err, w.Body)
		}
	}
	read(http.StatusOK, http.MethodGet, path, "")
	if !view.Enabled || len(view.Lessons) != 2 || view.Lessons[0].ID != "lesson-a" || view.Lessons[0].Stale ||
		!view.Lessons[1].Stale || view.Lessons[0].Sources[0].TodoID != "todo-old" || view.Lessons[0].Sources[0].Title != "A completed task" {
		t.Fatalf("list = %+v", view)
	}
	read(http.StatusOK, http.MethodPut, path+"/lesson-a", `{"text":"Ask the owner which account to use first."}`)
	edited := view.Lessons[0]
	if edited.ID == "lesson-a" || edited.Text != "Ask the owner which account to use first." || !edited.Edited || edited.Seen != 1 ||
		edited.Kind != kb.LessonMissingContext {
		t.Fatalf("edited = %+v", edited)
	}
	read(http.StatusConflict, http.MethodPut, path+"/lesson-a", `{"text":"An edit from an old page."}`)
	if view.Code != "lesson_changed" || len(view.Lessons) != 2 || view.Lessons[0].ID != edited.ID {
		t.Fatalf("stale edit = %+v", view)
	}
	if w := serve(http.MethodPut, path+"/"+edited.ID, `{"text":"  "}`); w.Code != http.StatusBadRequest {
		t.Fatalf("an empty edit got %d", w.Code)
	}
	if w := serve(http.MethodDelete, path+"/lesson-none", ""); w.Code != http.StatusNotFound {
		t.Fatalf("an unknown lesson got %d", w.Code)
	}
	read(http.StatusOK, http.MethodDelete, path+"/"+edited.ID, "")
	if len(view.Lessons) != 1 || view.Lessons[0].ID != "lesson-b" {
		t.Fatalf("after delete = %+v", view)
	}
	cur := e.ProjectLessons("example-project")
	if len(cur.Retired) != 1 {
		t.Fatalf("after delete: found %d tombstones, want one", len(cur.Retired))
	}
	for _, tc := range []struct {
		name, text, sameAs string
	}{
		{name: "edited text", text: "ask the owner, which account to use first"},
		{name: "original text", text: "Ask which account to use."},
		{name: "tombstone ID", text: "Confirm the account before starting.", sameAs: cur.Retired[0].ID},
		{name: "edited ID", text: "Confirm the account before starting.", sameAs: edited.ID},
		{name: "original ID", text: "Confirm the account before starting.", sameAs: "lesson-a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			found := []kb.FoundLesson{kb.NewFoundLesson(kb.LessonMissingContext, tc.text, tc.sameAs)}
			if again := kb.PlanLessons(cur, "todo-new", kb.LessonKeyForCompletion("todo-new", now), now, found); len(again) > 0 {
				t.Fatalf("a deleted lesson came back: %+v", again)
			}
		})
	}
	if w := serve(http.MethodGet, "/api/v1/kb/projects/no-such-project/lessons", ""); w.Code != http.StatusNotFound {
		t.Fatalf("an unknown project got %d", w.Code)
	}
}
