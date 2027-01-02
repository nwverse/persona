package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// eventStore keeps the work events too, as the database returns them.
type eventStore struct {
	*backlogStore
	eventsMu sync.Mutex
	events   []db.WorkEvent
}

func (s *eventStore) PutSessionWork(context.Context, db.SessionWork) error { return nil }
func (s *eventStore) SessionWorks(context.Context, time.Time) ([]db.SessionWork, error) {
	return nil, nil
}
func (s *eventStore) PruneSessionWork(context.Context, time.Time) error { return nil }

func (s *eventStore) AddWorkEvent(_ context.Context, e db.WorkEvent) error {
	raw, err := json.Marshal(e.Detail)
	if err != nil {
		return err
	}
	e.Detail = nil
	if err := json.Unmarshal(raw, &e.Detail); err != nil {
		return err
	}
	s.eventsMu.Lock()
	defer s.eventsMu.Unlock()
	s.events = append(s.events, e)
	return nil
}

func (s *eventStore) WorkEvents(_ context.Context, since time.Time) ([]db.WorkEvent, error) {
	s.eventsMu.Lock()
	defer s.eventsMu.Unlock()
	var out []db.WorkEvent
	for _, e := range s.events {
		if !e.At.Before(since) {
			out = append(out, e)
		}
	}
	return out, nil
}

// TestSupervisionRoundsAreMeasured: one task comes back while the conversation works and a second one two minutes
// later, so both are told in one round when it is idle again.
func TestSupervisionRoundsAreMeasured(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const conversation = "main-conv"
		start := time.Now().UTC()
		st := &eventStore{backlogStore: newBacklogStore(false)}
		st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": conversation})
		pending := map[string]any{}
		for id, raised := range map[string]time.Time{"todo_first": start, "todo_second": start.Add(2 * time.Minute)} {
			st.todos = append(st.todos, db.TodoRow{ID: id, Title: "Title of " + id, CreatedAt: start, UpdatedAt: start})
			st.supervision = append(st.supervision, db.TodoSupervisionRow{TodoID: id, Supervisor: conversation, State: "pending_review", UpdatedAt: start})
			pending[id+"|"+supervisequeue.SigReview] = map[string]any{"Todo": id, "Kind": supervisequeue.SigReview, "Key": "done", "At": raised, "NotBefore": raised}
		}
		st.seedSetting(relaySettingKey, map[string]any{"supervise_pending": pending})
		session := proto.Session{SessionID: conversation, MachineID: "server", Assistant: true, Status: proto.StatusWorking}
		hub := &backlogHub{sessions: []proto.Session{session}}
		svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
		rounds := func() string {
			t.Helper()
			rec := httptest.NewRecorder()
			svc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/availability?hours=1", nil))
			var view struct {
				Rounds json.RawMessage `json:"supervision_rounds"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &view); rec.Code != http.StatusOK || err != nil {
				t.Fatalf("availability: %d %s, %v", rec.Code, rec.Body, err)
			}
			return string(view.Rounds)
		}
		for minute := range 8 {
			if minute == 5 {
				session.Status = proto.StatusIdle
			}
			hub.mu.Lock()
			hub.sessions[0] = session
			hub.mu.Unlock()
			svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: []proto.Session{session}})
			<-time.After(time.Minute)
			synctest.Wait()
			if minute == 4 {
				if got := rounds(); got != `{"by_role":{}}` {
					t.Fatalf("before the first round: %s", got)
				}
			}
		}
		var got struct {
			Since  *time.Time `json:"recorded_since"`
			ByRole map[string]struct {
				Rounds, Signals, Joined int
				Wait                    map[string]struct {
					N      int
					Median float64 `json:"median_seconds"`
					P90    float64 `json:"p90_seconds"`
				}
			} `json:"by_role"`
		}
		raw := rounds()
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Fatal(err)
		}
		main := got.ByRole["main"]
		wait := main.Wait["return"]
		if got.Since == nil || len(got.ByRole) != 1 || main.Rounds != 1 || main.Signals != 2 || main.Joined != 1 || wait.N != 2 || wait.P90-180 < 120 || wait.P90 >= 360 {
			t.Errorf("one round of two returns, the second of them joining it, reads %s", raw)
		}
		if strings.Contains(raw, "todo_") || strings.Contains(raw, "Title") {
			t.Errorf("the metrics name a task: %s", raw)
		}
	})
}
