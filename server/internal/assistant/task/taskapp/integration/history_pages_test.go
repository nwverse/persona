package integration_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// Start a fresh manager after archival. Both pagers must reach the earliest
// review without repeating a boundary, and neither may expose a private task.
func TestArchivedHistoryHTTPPagesAndPermissions(t *testing.T) {
	const id = "todo_history_pages"
	const total = 26
	ctx := t.Context()
	at := time.Now().UTC().AddDate(0, 0, -30).Truncate(time.Second)
	private := identity.HealthDir("/example/home")
	svc, hub := newToldManager(t, func(d *db.DB) {
		mustSeedSetting(t, d.PutSetting(ctx, "assistant", map[string]any{"machine_id": "server", "main": apartChat, "todos_v2": true, "tasks_kernel": true}))
		mustSeedSetting(t, d.CreateTodo(ctx, db.TodoRow{ID: id, Title: "Review the garden plan", ItemType: db.ItemTypeTask, CreatedAt: at, UpdatedAt: at}))
		_, err := d.LinkTodoAgent(ctx, id, "box", "private-worker", "Worker", private, "claude", "", at)
		mustSeedSetting(t, err)
		var events []map[string]any
		for i := range total {
			events = append(events, map[string]any{"at": at.AddDate(0, 0, i+1), "verdict": "rework", "note": fmt.Sprintf("revision-%02d", i)})
		}
		raw, err := json.Marshal(events)
		mustSeedSetting(t, err)
		mustSeedSetting(t, d.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: id, Supervisor: apartChat, State: "pending_review", UpdatedAt: time.Now().UTC(), Reviews: raw}))
		var archived int
		if err := d.QueryRow(ctx, `SELECT count(*) FROM todo_history_segments WHERE todo_id=$1`, id).Scan(&archived); err != nil || archived != total-20 {
			t.Fatal("missing archive fixture", err)
		}
	})
	hub.setSessions("box", proto.Session{SessionID: "private-worker", MachineID: "box", Cwd: private, Status: proto.StatusIdle, State: proto.StateIdle, Agent: "claude"})
	read := func(path, role string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set(assistant.RoleHeader, role)
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, r)
		return w
	}
	hidden := func(path string) {
		t.Helper()
		w := read(path, "extension")
		if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "revision-") {
			t.Fatalf("private history at %s: %d", path, w.Code)
		}
	}
	for _, path := range []string{"/api/v1/todos/" + id + "/timeline", "/api/v1/tasks/" + id + "/rounds"} {
		hidden(path)
		before := ""
		seen := map[string]bool{}
		notes := map[string]int{}
		for {
			w := read(path+"?limit=4&before="+url.QueryEscape(before), "full")
			var page assistantwire.TodoTimeline
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Rounds) == 0 || len(page.Rounds) > 4 {
				t.Fatalf("read %s: %d, %d rounds", path, w.Code, len(page.Rounds))
			}
			for _, r := range page.Rounds {
				if seen[r.ID] {
					t.Fatalf("repeated round %q", r.ID)
				}
				seen[r.ID] = true
				for _, e := range r.Entries {
					notes[e.Text]++
				}
			}
			if !page.More {
				break
			}
			before = page.Rounds[0].ID
		}
		if len(seen) <= 4 {
			t.Fatal("expected multiple pages")
		}
		for i := range total {
			if notes[fmt.Sprintf("revision-%02d", i)] != 1 {
				t.Fatalf("%s missing or duplicated review %d", path, i)
			}
		}
	}
	for _, path := range []string{"/api/v1/todos/" + id + "/trace", "/api/v1/todos/" + id + "/journey"} {
		hidden(path)
		w := read(path, "full")
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "revision-00") {
			t.Fatalf("%s lost archived supervision: %d", path, w.Code)
		}
	}
}
