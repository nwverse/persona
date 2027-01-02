package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// listHub is a hub with one computer that lists no runs: the list reads need nothing else of it.
type listHub struct{}

func (listHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Owner: "owner", Locale: "en", Assistant: assistantwire.Placement{MachineID: "server", Machines: []string{"server"}}}, nil
}

func (listHub) DeviceCall(_ context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case assistantwire.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": []proto.Session{}})
	case assistantwire.DeviceSessionItems:
		return json.Marshal(map[string]any{"items": []proto.Item{}})
	default:
		return json.Marshal(map[string]any{})
	}
}

func (listHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (listHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.Marshal(map[string]any{})
}
func (listHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (listHub) Broadcast(context.Context, assistant.Broadcast) {}
func (listHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}
func (listHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (listHub) Tell(string, any) error                                   { return nil }

// listWorld is a manager on a database of its own holding n finished, reviewed tasks from the main conversation, as a
// long-used hub holds them.
type listWorld struct {
	s        *assistant.Service
	database *db.DB
}

func newListWorld(tb testing.TB, n int) *listWorld {
	tb.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		tb.Skip(dbtest.Env + " not set")
	}
	url, drop, err := dbtest.Own(context.Background(), base)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(drop)
	database, err := db.Open(context.Background(), url, db.ManagerSet)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(database.Close)
	database.UseTodoState(statestore.Machine{})
	ctx := context.Background()
	start := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	for i := range n {
		at := start.Add(time.Duration(i) * time.Minute)
		done := at.Add(40 * time.Minute)
		id := fmt.Sprintf("todo_scale%06d", i)
		if err := database.CreateTodo(ctx, db.TodoRow{ID: id, Title: fmt.Sprintf("fix the login crash %d", i),
			Notes: "the login page crashes in landscape", CreatedAt: at, UpdatedAt: done, DoneAt: &done, Origin: "conv1",
			DoneBy: "review", DoneReason: "merged and covered by a UI test"}); err != nil {
			tb.Fatal(err)
		}
		reviews, _ := json.Marshal([]todobook.TaskReview{{At: done, Verdict: todobook.ReviewAccepted, Note: "merged and covered by a UI test",
			Checks: []todobook.ReviewCheck{{Criterion: "PR merged to main", Met: true, Evidence: "merged at 3f2c1ab"},
				{Criterion: "a test covers landscape", Met: true, Evidence: "LoginLandscapeUITests"}}}})
		if err := database.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: id, Supervisor: "conv1",
			DoneWhen: []string{"PR merged to main", "a test covers landscape"}, ExpectMinutes: 30, State: todobook.ReviewAccepted,
			Reviews: reviews, UpdatedAt: done}); err != nil {
			tb.Fatal(err)
		}
	}
	store := repositorystore.New(database)
	s := assistant.New(assistant.Options{Hub: listHub{}, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})
	return &listWorld{s: s, database: database}
}

// get is one GET of path by the owner's device, conditional on inm when set.
func (w *listWorld) get(tb testing.TB, path, inm string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	if inm != "" {
		r.Header.Set("If-None-Match", inm)
	}
	rec := httptest.NewRecorder()
	w.s.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK && rec.Code != http.StatusNotModified {
		tb.Errorf("GET %s = %d %s", path, rec.Code, rec.Body.String())
	}
	return rec
}

// do is one write by the owner's device.
func (w *listWorld) do(tb testing.TB, method, path, body string) *httptest.ResponseRecorder {
	tb.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	w.s.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
		tb.Fatalf("%s %s = %d %s", method, path, rec.Code, rec.Body.String())
	}
	return rec
}

// bumpSeq commits a write that moves todo_list_seq and nothing the list shows, as a write to another field of a to-do
// table does: every list cache misses and the list is built again.
func (w *listWorld) bumpSeq(tb testing.TB) {
	if err := w.database.Transaction(context.Background(), func(tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), `UPDATE todo_list_seq SET seq = seq + 1 WHERE singleton = 1`)
		return err
	}); err != nil {
		tb.Error(err)
	}
}
