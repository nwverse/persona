package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// laneStore keeps the work events too, as the database returns them.
type laneStore struct {
	*backlogStore
	eventsMu sync.Mutex
	events   []db.WorkEvent
}

func (s *laneStore) PutSessionWork(context.Context, db.SessionWork) error { return nil }
func (s *laneStore) SessionWorks(context.Context, time.Time) ([]db.SessionWork, error) {
	return nil, nil
}
func (s *laneStore) PruneSessionWork(context.Context, time.Time) error { return nil }

func (s *laneStore) AddWorkEvent(_ context.Context, e db.WorkEvent) error {
	raw, err := json.Marshal(e.Detail)
	if err == nil {
		e.Detail = nil
		err = json.Unmarshal(raw, &e.Detail)
	}
	s.eventsMu.Lock()
	defer s.eventsMu.Unlock()
	s.events = append(s.events, e)
	return err
}

func (s *laneStore) WorkEvents(_ context.Context, since time.Time) ([]db.WorkEvent, error) {
	s.eventsMu.Lock()
	defer s.eventsMu.Unlock()
	return slices.DeleteFunc(slices.Clone(s.events), func(e db.WorkEvent) bool { return e.At.Before(since) }), nil
}

// laneModule is a module that routes owner messages, and keeps those it was asked about.
type laneModule struct {
	mu    *sync.Mutex
	asked *[]modapi.OwnerMessage
}

func (laneModule) Info() modapi.Info {
	return modapi.Info{ID: "front-lane", API: modapi.API, Origin: modapi.OriginBuiltin, Feature: "module.front-lane", Title: "Front lane", Categories: []string{"apps"}, Tier: modapi.TierAdvanced}
}
func (laneModule) Register(modapi.Host) error { return nil }
func (m laneModule) RouteOwnerMessage(_ context.Context, msg modapi.OwnerMessage) modapi.OwnerMessageRoute {
	m.mu.Lock()
	defer m.mu.Unlock()
	*m.asked = append(*m.asked, msg)
	return modapi.OwnerMessageRoute{Outcome: modapi.OwnerMessageLeadTo, Lead: "lead-conv", By: "model"}
}

// The front lane only measures: each message goes to the main conversation with the parameters it has without the lane,
// and nothing of it is kept but where it would have gone.
func TestFrontLaneShadow(t *testing.T) {
	const words = "Please move the blue button"
	for name, tc := range map[string]struct {
		lab        string // the stored choice, as JSON
		status     string
		to         string
		human      bool
		via        any
		ids        []string
		want       int
		withModule bool
	}{
		"a busy main conversation":   {"true", proto.StatusWorking, "main-conv", true, nil, []string{"message-0001"}, 1, true},
		"a retry is one message":     {"true", proto.StatusWorking, "main-conv", true, nil, []string{"message-0001", "message-0001", "message-0002"}, 2, true},
		"an idle main conversation":  {"true", proto.StatusIdle, "main-conv", true, nil, []string{"message-0001"}, 0, true},
		"another conversation":       {"true", proto.StatusWorking, "side-conv", true, nil, []string{"message-0001"}, 0, true},
		"not the owner":              {"true", proto.StatusWorking, "main-conv", false, nil, []string{"message-0001"}, 0, true},
		"shared from another app":    {"true", proto.StatusWorking, "main-conv", true, "share", []string{"message-0001"}, 0, true},
		"never turned on":            {"null", proto.StatusWorking, "main-conv", true, nil, []string{"message-0001"}, 0, true},
		"turned off":                 {"false", proto.StatusWorking, "main-conv", true, nil, []string{"message-0001"}, 0, true},
		"a build without the module": {"true", proto.StatusWorking, "main-conv", true, nil, []string{"message-0001"}, 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var asked []modapi.OwnerMessage
				lane := laneModule{new(sync.Mutex), &asked}
				send := func(lab string, modules []modapi.Module) (sent []string, st *laneStore, svc *assistant.Service) {
					st = &laneStore{backlogStore: newBacklogStore(false)}
					st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": "main-conv", "front_lane_shadow": json.RawMessage(lab)})
					var sessions []proto.Session
					for _, id := range []string{"main-conv", "side-conv"} {
						sessions = append(sessions, proto.Session{SessionID: id, MachineID: "server", Assistant: true, Status: tc.status, LastText: "Sorting the inbox"})
					}
					hub := &backlogHub{sessions: sessions}
					svc = assistant.New(assistant.Options{Hub: hub, Devices: autoReviewDevices{hub: &autoReviewHub{sessions: map[string][]proto.Session{"server": sessions}}}, Store: func() assistant.Store { return st }, Modules: modules})
					svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: sessions})
					synctest.Wait()
					for _, id := range tc.ids {
						params := map[string]any{"text": words, "client_msg_id": id}
						if tc.via != nil {
							params["via"] = tc.via
						}
						got, err := svc.SendParams(t.Context(), assistant.SendParams{MachineID: "server", SessionID: tc.to, Human: tc.human, Params: params})
						if err != nil {
							t.Fatal(err)
						}
						raw, err := json.Marshal(got)
						if err != nil {
							t.Fatal(err)
						}
						sent = append(sent, string(raw))
					}
					synctest.Wait()
					return sent, st, svc
				}
				modules := []modapi.Module{}
				plain, _, _ := send("null", modules)
				if tc.withModule {
					modules = append(modules, lane)
				}
				sent, st, svc := send(tc.lab, modules)
				if !slices.Equal(sent, plain) {
					t.Errorf("the message goes out as %s, without the lane as %s", sent, plain)
				}
				if len(asked) != tc.want {
					t.Fatalf("the lane was asked about %d messages, want %d", len(asked), tc.want)
				}
				for _, m := range asked {
					if m.Text != words || m.Doing != "Sorting the inbox" || m.Ask == nil {
						t.Errorf("the lane was asked about %+v", m)
					}
				}
				rec := httptest.NewRecorder()
				svc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/availability?hours=1", nil))
				var view struct {
					Shadow *struct {
						Outcomes map[string]map[string]int
						By       map[string]int
					} `json:"front_lane_shadow"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
					t.Fatal(err)
				}
				switch {
				case tc.want == 0 && view.Shadow != nil:
					t.Errorf("nothing was measured, and the metrics read %+v", view.Shadow)
				case tc.want > 0 && (view.Shadow == nil || view.Shadow.Outcomes["unknown_round"]["route"] != tc.want || view.Shadow.By["model"] != tc.want):
					t.Errorf("the metrics read %s", rec.Body)
				}
				for _, e := range st.events {
					if raw, _ := json.Marshal(e.Detail); strings.Contains(string(raw), "button") || strings.Contains(string(raw), "lead-conv") || strings.Contains(string(raw), "message-00") {
						t.Errorf("an event keeps %s", raw)
					}
				}
			})
		})
	}
}
