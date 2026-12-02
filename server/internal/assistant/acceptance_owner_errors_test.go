package assistant

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type ownerPassFailureStore struct {
	*db.DB
	failure error
}

func (d *ownerPassFailureStore) ReviewTodo(context.Context, string, string, bool, time.Time, *db.TodoSupervisionRow, *db.FeedRow, db.TodoReviewGuard, func() error) (*db.TodoRow, bool, error) {
	return nil, false, d.failure
}

func TestOwnerPassReportsClosureFailure(t *testing.T) {
	for _, tc := range []struct {
		name          string
		cause         error
		status        int
		code, message string
	}{
		{"delivery", db.ErrTodoDeliveryChanged, 422, "todo_accept_delivery_changed", "交付记录"},
		{"repository", db.ErrTodoRepositoryRevision, 422, "todo_accept_delivery_changed", "交付记录"},
		{"round", db.ErrTodoStateConflict, 422, "todo_accept_round_changed", "验收轮次"},
		{"storage", errors.New("synthetic closure failure"), 503, "todo_accept_store_unavailable", "保存验收结果"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &ownerPassFailureStore{DB: todoTestDB(t), failure: tc.cause}
			s, _, todo := acceptedForUserCheckOn(t, store)
			ask := askOf(s, todo.ID)
			var mu sync.Mutex
			var logs []string
			s.logf = func(format string, args ...any) {
				mu.Lock()
				defer mu.Unlock()
				logs = append(logs, fmt.Sprintf(format, args...))
			}
			r := httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+todo.ID+"/accept", strings.NewReader(`{"asked_at":"`+ask.AskedAt.Format(timeKeyLayout)+`"}`))
			r.Header.Set("Accept-Language", "zh-Hans")
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, r)
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.code) || !strings.Contains(rec.Body.String(), tc.message) {
				t.Fatalf("Pass failure = %d %s", rec.Code, rec.Body.String())
			}
			mu.Lock()
			logged := strings.Join(logs, "\n")
			mu.Unlock()
			if !strings.Contains(logged, "commit reviewed todo") || !strings.Contains(logged, tc.cause.Error()) {
				t.Fatalf("missing closure cause: %s", logged)
			}
			if a := askOf(s, todo.ID); !a.AcceptedAt.IsZero() || todoNow(s, todo.ID).DoneAt != nil {
				t.Fatal("failed Pass was consumed")
			}
		})
	}
}

func TestOwnerPassWithMergedDeliveryAndOfflineAgent(t *testing.T) {
	store := todoTestDB(t)
	s, f, todo, _, _ := conclusionServiceOn(t, store, false)
	s.deploy.forge = &fakeForge{merged: true}
	s.setTaskStage(t.Context(), todo.ID, "review", "https://github.com/example/app/pull/42")
	waitsForReview(t, s, f, todo.ID, "The layout is ready to inspect.")
	f.judge = `{"changed":"The layout is updated","link":"","how":"Inspect the task page"}`
	reviewTask(t, s, todo.ID, map[string]any{"verdict": "accepted", "user_check": true, "checks": completeReviewChecks(todoNow(s, todo.ID))})
	f.setSessions("box", []proto.Session{}...)
	ask := askOf(s, todo.ID)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+todo.ID+"/accept", strings.NewReader(`{"asked_at":"`+ask.AskedAt.Format(timeKeyLayout)+`"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("offline owner Pass: %d %s", rec.Code, rec.Body.String())
	}
	got := todoNow(s, todo.ID)
	if got.DoneAt == nil || got.Supervision.State != reviewAccepted {
		t.Fatalf("Pass did not close task: %+v", got)
	}
}
