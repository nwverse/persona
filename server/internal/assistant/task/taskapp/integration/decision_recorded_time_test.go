package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The store the manager runs on returns each decision as recorded. agentdelivery.SaveDecision would otherwise fall back in
// silence. The check is not in platformtest, which the packages agentdelivery imports use in their tests.
var _ agentdelivery.DecisionSaver = (*repositorystore.Store)(nil)

// lateDecisionStore records every decision at recordedAt, as Postgres does for an owner decision that waited for a
// cancel intent.
type lateDecisionStore struct {
	*larkGrantStore
	recordedAt time.Time
}

func (s *lateDecisionStore) SaveTodoDecision(ctx context.Context, r db.TodoDecisionRow) (db.TodoDecisionRow, bool, error) {
	r.CreatedAt = s.recordedAt
	ok, err := s.InsertTodoDecision(ctx, r)
	return r, ok, err
}

func (s *lateDecisionStore) ApplyFeedDecision(ctx context.Context, _ db.FeedRow, _ json.RawMessage, r db.TodoDecisionRow, _ time.Time) (db.TodoDecisionRow, bool, error) {
	return s.SaveTodoDecision(ctx, r)
}

// The to-do already carries the cancel intent's time, later than any clock a writer samples here. Apps reload a to-do's
// decisions when its updated_at moves, so every writer must announce the time the store recorded.
func TestDecisionWritersAnnounceTheRecordedTime(t *testing.T) {
	const id = "todo_late"
	serve := func(t *testing.T, s *assistant.Service, method, path, body string, out any) {
		t.Helper()
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, ownerHTTPReq(method, path, body, true))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s = %d %s", method, path, rec.Code, rec.Body.String())
		}
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name  string
		write func(t *testing.T, s *assistant.Service, st *lateDecisionStore)
	}{
		{"post decisions", func(t *testing.T, s *assistant.Service, st *lateDecisionStore) {
			var out struct {
				Decision db.TodoDecisionRow `json:"decision"`
			}
			serve(t, s, http.MethodPost, "/api/v1/todos/"+id+"/decisions", `{"question":"Keep it?","choice":"Keep"}`, &out)
			if !out.Decision.CreatedAt.Equal(st.recordedAt) {
				t.Fatalf("response created_at=%v, want %v", out.Decision.CreatedAt, st.recordedAt)
			}
		}},
		{"answered card", func(_ *testing.T, s *assistant.Service, _ *lateDecisionStore) {
			s.InteractionResolved(context.Background(), assistant.InteractionResolved{Status: "resolved",
				Interaction: proto.Interaction{ID: "ix_late", MachineID: "box", SessionID: "s1", Kind: proto.IxQuestion, TodoID: id,
					Questions: []proto.Question{{Question: "Keep it?", Options: []proto.QuestionOption{{Label: "Keep"}}}}},
				Resolution: proto.Resolution{Answers: map[string]string{"Keep it?": "Keep"}}})
		}},
		{"dismissed draft", func(t *testing.T, s *assistant.Service, _ *lateDecisionStore) {
			var out map[string]any
			serve(t, s, http.MethodPost, "/api/v1/assistant/feed/card_late/dismiss", `{"draft":"On it."}`, &out)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			intentAt := time.Now().UTC().Truncate(time.Microsecond).Add(time.Hour)
			st := &lateDecisionStore{larkGrantStore: newLarkGrantStore(), recordedAt: intentAt.Add(time.Microsecond)}
			st.todos[id] = db.TodoRow{ID: id, Title: "Follow-up", CreatedAt: intentAt.Add(-2 * time.Hour), UpdatedAt: intentAt}
			st.feed = []db.FeedRow{{ID: "card_late", Conversation: "conv", Kind: "message", Ref: "mail:1", At: intentAt.Add(-90 * time.Minute),
				Body: json.RawMessage(`{"todo_id":"` + id + `","draft":"On it.","progress_version":"p1","message_version":"m1"}`)}}
			s := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return st }})
			tc.write(t, s, st)
			if rows, _ := st.ListTodoDecisions(t.Context(), id, true); len(rows) != 1 || !rows[0].CreatedAt.Equal(st.recordedAt) {
				t.Fatalf("stored decisions: %+v", rows)
			}
			var got struct {
				Todo struct {
					UpdatedAt time.Time `json:"updated_at"`
				} `json:"todo"`
			}
			serve(t, s, http.MethodGet, "/api/v1/todos/"+id, "", &got)
			if !got.Todo.UpdatedAt.Equal(st.recordedAt) {
				t.Fatalf("the kept to-do's updated_at=%v, want the recorded %v", got.Todo.UpdatedAt, st.recordedAt)
			}
		})
	}
}
