package integration_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// laneStore keeps the work events too, as the database returns them.
type laneStore struct {
	*backlogStore
	eventsMu sync.Mutex
	events   []db.WorkEvent
	claims   []db.FrontLaneClaim
	toldBy   map[string]string
	feed     []db.FeedRow
}

func (s *laneStore) AppendFeed(_ context.Context, row db.FeedRow) error {
	s.eventsMu.Lock()
	defer s.eventsMu.Unlock()
	s.feed = append(s.feed, row)
	return nil
}

func (s *laneStore) FeedItem(_ context.Context, id string) (*db.FeedRow, error) {
	s.eventsMu.Lock()
	defer s.eventsMu.Unlock()
	if i := slices.IndexFunc(s.feed, func(r db.FeedRow) bool { return r.ID == id }); i >= 0 {
		return &s.feed[i], nil
	}
	return nil, nil
}

func (s *laneStore) FrontLaneClaim(_ context.Context, conversation, id string) (db.FrontLaneClaim, bool, error) {
	s.eventsMu.Lock()
	defer s.eventsMu.Unlock()
	i := slices.IndexFunc(s.claims, func(c db.FrontLaneClaim) bool { return c.Conversation == conversation && c.ClientMsgID == id })
	if i < 0 {
		return db.FrontLaneClaim{}, false, nil
	}
	return s.claims[i], true, nil
}

func (s *laneStore) ClaimFrontLane(ctx context.Context, c db.FrontLaneClaim) (db.FrontLaneClaim, error) {
	if old, ok, _ := s.FrontLaneClaim(ctx, c.Conversation, c.ClientMsgID); ok {
		return old, nil
	}
	s.eventsMu.Lock()
	defer s.eventsMu.Unlock()
	s.claims = append(s.claims, c)
	return c, nil
}

func (s *laneStore) FrontLaneAnswers(_ context.Context, _ string, _ time.Time, _ int) (out []db.FrontLaneClaim, _ error) {
	s.eventsMu.Lock()
	defer s.eventsMu.Unlock()
	return slices.DeleteFunc(slices.Clone(s.claims), func(c db.FrontLaneClaim) bool { return c.Claim != db.FrontLaneFront }), nil
}

func (s *laneStore) TellFrontLane(ctx context.Context, _, by string) ([]db.FrontLaneClaim, error) {
	rows, _ := s.FrontLaneAnswers(ctx, "", time.Time{}, 0)
	s.eventsMu.Lock()
	defer s.eventsMu.Unlock()
	if s.toldBy == nil {
		s.toldBy = map[string]string{}
	}
	rows = slices.DeleteFunc(rows, func(c db.FrontLaneClaim) bool { return s.toldBy[c.ClientMsgID] != "" && s.toldBy[c.ClientMsgID] != by })
	for _, c := range rows {
		s.toldBy[c.ClientMsgID] = by
	}
	return rows, nil
}

func (s *laneStore) FrontLaneNotTold(_ context.Context, _, by string) error {
	s.eventsMu.Lock()
	defer s.eventsMu.Unlock()
	maps.DeleteFunc(s.toldBy, func(_, t string) bool { return t == by })
	return nil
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
	if strings.HasSuffix(msg.Text, "?") {
		return modapi.OwnerMessageRoute{Outcome: modapi.OwnerMessageAnswer, By: "model"}
	}
	return modapi.OwnerMessageRoute{Outcome: modapi.OwnerMessageLeadTo, Lead: "lead-conv", By: "model"}
}
func (laneModule) AnswerOwnerMessage(ctx context.Context, msg modapi.OwnerMessage) string {
	return "Two left. " + msg.Read(ctx, modapi.OwnerMessageNow, "")[:3] + msg.Read(ctx, "anything else", "")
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

// A message that the front lane answers reaches the main conversation once, as something already settled, and a manager
// that restarted keeps to what the one before it decided. Anything else goes out as it does without the front lane.
func TestFrontLaneAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := &laneStore{backlogStore: newBacklogStore(false)}
		st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": "main-conv", "front_lane": true, "front_lane_shadow": true})
		start := func(status string) (*assistant.Service, *[]modapi.OwnerMessage) {
			asked := &[]modapi.OwnerMessage{}
			sessions := []proto.Session{{SessionID: "main-conv", MachineID: "server", Assistant: true, Status: status}}
			svc := assistant.New(assistant.Options{Hub: &backlogHub{sessions: sessions}, Modules: []modapi.Module{laneModule{new(sync.Mutex), asked}},
				Devices: autoReviewDevices{hub: &autoReviewHub{sessions: map[string][]proto.Session{"server": sessions}}}, Store: func() assistant.Store { return st }})
			svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: sessions})
			synctest.Wait()
			return svc, asked
		}
		send := func(svc *assistant.Service, id, text string) map[string]any {
			t.Helper()
			out, err := svc.SendParams(t.Context(), assistant.SendParams{MachineID: "server", SessionID: "main-conv", Human: true, FrontLane: true,
				Params: map[string]any{"text": text, "client_msg_id": id}})
			if err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			return out
		}
		taken := func(out map[string]any) bool { return out[assistantwire.FrontLaneTakenParam] == true }
		answers := func() (out []assistantwire.FrontLaneAnswer) {
			t.Helper()
			for _, row := range st.feed {
				var body assistantwire.FeedNoticeBody
				if err := json.Unmarshal(row.Body, &body); err != nil || row.Kind != "notice" || row.Conversation != "main-conv" {
					t.Fatalf("%v in the feed: %v", row, err)
				}
				if body.FrontLane != nil && strings.Contains(body.Text, body.FrontLane.Said) && strings.Contains(body.Text, body.FrontLane.Answer) {
					out = append(out, *body.FrontLane)
				}
			}
			return out
		}

		svc, asked := start(proto.StatusWorking)
		if out := send(svc, "message-0001", "How many are left?"); !taken(out) || len(out) != 1 {
			t.Fatalf("a question goes out as %v", out)
		}
		if got := answers(); len(got) != 1 || got[0].ClientMsgID != "message-0001" || got[0].Said != "How many are left?" || !strings.HasPrefix(got[0].Answer, "Two left. ") || len(got[0].Answer) != len("Two left. Mon") {
			t.Fatalf("answers = %+v", got)
		}
		out := send(svc, "message-0002", "Start the next one")
		if text, _ := out["text"].(string); taken(out) || strings.Count(text, "How many are left?") != 1 || !strings.HasSuffix(text, "Start the next one") {
			t.Fatalf("work goes out as %q", text)
		}
		if len(*asked) != 2 {
			t.Errorf("the front lane was asked %d times, want once for each message", len(*asked))
		}

		// The manager restarts, the conversation is idle by now, and the app tries both again.
		svc, asked = start(proto.StatusIdle)
		if !taken(send(svc, "message-0001", "How many are left?")) || len(answers()) != 1 {
			t.Error("the answered message was delivered or answered again")
		}
		if again := send(svc, "message-0002", "Start the next one"); again["text"] != out["text"] {
			t.Errorf("the retry goes out as %q, the first try as %q", again["text"], out["text"])
		}
		if out := send(svc, "message-0003", "How many are left?"); taken(out) || out["text"] != "How many are left?" {
			t.Errorf("an idle conversation gets %v", out)
		}
		// What the idle conversation was given is its own, also when the retry finds it working.
		svc, asked = start(proto.StatusWorking)
		if taken(send(svc, "message-0003", "How many are left?")) || len(*asked) != 0 {
			t.Error("a message the conversation has was answered as well")
		}
		// A message that carried what was settled and did not go in leaves it to the next one.
		svc.ConversationSent(t.Context(), assistant.ConversationSent{MachineID: "server", SessionID: "main-conv", ClientMsgID: "message-0002", Outcome: assistantwire.ConversationFailed})
		if text, _ := send(svc, "message-0004", "And the one after")["text"].(string); strings.Count(text, "How many are left?") != 1 {
			t.Errorf("the next message goes out as %q", text)
		}
	})
}
