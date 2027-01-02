package integration_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// dispositionTestStore extends larkGrantStore with in-memory ReviewTodo support so
// accepted/cancelled task_review writes and todo_decisions run deterministically without Postgres.
type dispositionTestStore struct {
	*larkGrantStore
}

func newDispositionTestStore() *dispositionTestStore {
	return &dispositionTestStore{larkGrantStore: newLarkGrantStore()}
}

type dispositionReviewTxReads struct{ s *dispositionTestStore }

func (r dispositionReviewTxReads) TodoRowForReview(_ context.Context, todoID string) (db.TodoRow, bool, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	row, ok := r.s.todos[todoID]
	return row, ok, nil
}

func (r dispositionReviewTxReads) TodoSupervisionForReview(_ context.Context, todoID string) (db.TodoSupervisionRow, bool, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	sup, ok := r.s.sups[todoID]
	return sup, ok, nil
}

func (r dispositionReviewTxReads) TodoDecisionsForReview(_ context.Context, todoID string) ([]db.TodoDecisionRow, error) {
	return r.s.ListTodoDecisions(context.Background(), todoID, false)
}

func (s *dispositionTestStore) ReviewTodo(
	ctx context.Context,
	id, reason string,
	accepted bool,
	at time.Time,
	review *db.TodoSupervisionRow,
	notice *db.FeedRow,
	expected db.TodoReviewGuard,
	guard func() error,
) (*db.TodoRow, bool, error) {
	if expected.CheckTx != nil {
		if err := expected.CheckTx(ctx, dispositionReviewTxReads{s}); err != nil {
			return nil, false, err
		}
	}
	if guard != nil {
		if err := guard(); err != nil {
			return nil, false, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.todos[id]
	if !ok {
		return nil, false, db.ErrTodoNotFound
	}
	doneBy := db.DoneByReview
	if !accepted {
		doneBy = db.DoneByCancelled
	}
	row.DoneAt = &at
	row.DoneBy = doneBy
	row.DoneReason = reason
	row.StartError = ""
	row.UpdatedAt = at
	s.todos[id] = row
	if review != nil {
		s.sups[id] = *review
	}
	if notice != nil {
		s.feed = append(s.feed, *notice)
	}
	cp := row
	return &cp, true, nil
}

type dispositionFixture struct {
	t     *testing.T
	s     *assistant.Service
	store *dispositionTestStore
	hub   *readonlyFollowupHub
}

func newDispositionFixture(t *testing.T) *dispositionFixture {
	t.Helper()
	store := newDispositionTestStore()
	hub := &readonlyFollowupHub{
		cleanupTestHub: &cleanupTestHub{workspaceStartHub: newWorkspaceStartHub("/example/home", "/code/app")},
		items:          map[string][]proto.Item{},
	}
	hub.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant"},
		proto.Session{SessionID: "conv_other", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant"},
	)
	if err := store.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id":   "server",
		"main":         "conv1",
		"tasks_kernel": true,
	}); err != nil {
		t.Fatal(err)
	}
	s := newService(assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return store },
		Logf:  func(string, ...any) {},
	})
	return &dispositionFixture{t: t, s: s, store: store, hub: hub}
}

func (f *dispositionFixture) seedInvestigation(id, title, origin, supervisor string, doneWhen []string, multiIssue bool) {
	f.t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	row := db.TodoRow{
		ID:        id,
		Title:     title,
		Origin:    origin,
		ItemType:  db.ItemTypeTask,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := f.store.CreateTodo(f.t.Context(), row); err != nil {
		f.t.Fatal(err)
	}
	sup := db.TodoSupervisionRow{
		TodoID:     id,
		Supervisor: supervisor,
		State:      "pending_review",
		DoneWhen:   doneWhen,
		Reviews:    json.RawMessage(`[]`),
		UpdatedAt:  now,
	}
	if multiIssue {
	}
	if err := f.store.PutTodoSupervision(f.t.Context(), sup); err != nil {
		f.t.Fatal(err)
	}
}

func (f *dispositionFixture) seedTodo(row db.TodoRow, sup *db.TodoSupervisionRow) {
	f.t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	if row.CreatedAt.IsZero() {
		row.CreatedAt = now
	}
	if row.UpdatedAt.IsZero() {
		row.UpdatedAt = now
	}
	if row.ItemType == "" {
		row.ItemType = db.ItemTypeTask
	}
	if err := f.store.CreateTodo(f.t.Context(), row); err != nil {
		f.t.Fatal(err)
	}
	if sup != nil {
		if sup.UpdatedAt.IsZero() {
			sup.UpdatedAt = now
		}
		if len(sup.Reviews) == 0 {
			sup.Reviews = json.RawMessage(`[]`)
		}
		if err := f.store.PutTodoSupervision(f.t.Context(), *sup); err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f *dispositionFixture) tool(conv, name string, args map[string]any) proto.ToolResult {
	f.t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		f.t.Fatal(err)
	}
	return f.s.Tool(f.t.Context(), assistant.ToolCall{
		Name:      name,
		MachineID: "server",
		SessionID: conv,
		Arguments: raw,
	})
}

func (f *dispositionFixture) httpJSON(method, path string, body any) (int, []byte) {
	f.t.Helper()
	var reader *strings.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			f.t.Fatal(err)
		}
		reader = strings.NewReader(string(b))
	} else {
		reader = strings.NewReader("")
	}
	req := httptest.NewRequestWithContext(f.t.Context(), method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.s.ServeHTTP(w, req)
	return w.Code, w.Body.Bytes()
}

func (f *dispositionFixture) repairDecisionArgs(todoID string) map[string]any {
	return map[string]any{
		"todo_id":         todoID,
		"verdict":         "needs_user",
		"prior_decision":  "none",
		"new_context":     "Investigation confirmed the Web model label displays stale names.",
		"why_owner":       "priority",
		"headline":        "Fix the Web model-label display bug?",
		"recommend":       "Fix",
		"cost_of_waiting": "Users keep seeing stale model names in the UI.",
		"options": []map[string]string{
			{"label": "Fix", "leads_to": "Approve opening a repair task and PR"},
			{"label": "Don't fix now", "leads_to": "Record the decision and close the follow-up"},
			{"label": "Already handled", "leads_to": "Close as already addressed elsewhere"},
		},
	}
}

func (f *dispositionFixture) readAsk(todoID string) (askedAt, how string, open bool) {
	f.t.Helper()
	var asks map[string]struct {
		AskedAt    string `json:"asked_at"`
		AcceptedAt string `json:"accepted_at"`
		How        string `json:"how"`
	}
	raw, ok := f.store.Raw("assistant.acceptance")
	if !ok || len(raw) == 0 {
		return "", "", false
	}
	if err := json.Unmarshal(raw, &asks); err != nil {
		f.t.Fatal(err)
	}
	a, ok := asks[todoID]
	if !ok || a.AskedAt == "" {
		return "", "", false
	}
	return a.AskedAt, a.How, a.AcceptedAt == ""
}
