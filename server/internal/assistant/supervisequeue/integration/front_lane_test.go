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
	"github.com/nwverse/persona/server/internal/assistant/conversation/frontlane"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	devicestate "github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// laneStore keeps the work events too, as the database returns them.
type laneStore struct {
	*backlogStore
	eventsMu sync.Mutex
	events   []db.WorkEvent
	claims   []db.FrontLaneClaim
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

func (s *laneStore) FrontLaneClaims(_ context.Context, conversation, id string) ([]db.FrontLaneClaim, error) {
	s.eventsMu.Lock()
	defer s.eventsMu.Unlock()
	return slices.DeleteFunc(slices.Clone(s.claims), func(c db.FrontLaneClaim) bool { return c.Conversation != conversation || c.ClientMsgID != id }), nil
}

var _ frontlane.Store = (*laneStore)(nil)

func (s *laneStore) ClaimFrontLane(ctx context.Context, parts ...db.FrontLaneClaim) ([]db.FrontLaneClaim, error) {
	if stands, _ := s.FrontLaneClaims(ctx, parts[0].Conversation, parts[0].ClientMsgID); len(stands) > 0 {
		return stands, nil
	}
	s.eventsMu.Lock()
	defer s.eventsMu.Unlock()
	s.claims = append(s.claims, parts...)
	return parts, nil
}

func (s *laneStore) ReturnFrontLane(_ context.Context, conversation, id string, part int, by string) (bool, error) {
	s.eventsMu.Lock()
	defer s.eventsMu.Unlock()
	i := slices.IndexFunc(s.claims, func(c db.FrontLaneClaim) bool {
		return c.Conversation == conversation && c.ClientMsgID == id && c.Part == part && c.Claim == db.FrontLaneLead
	})
	if i >= 0 {
		c := &s.claims[i]
		c.Claim, c.Lead, c.Said, c.ToldBy = db.FrontLaneMain, "", "", by
	}
	return i >= 0, nil
}

func beside(c db.FrontLaneClaim) bool {
	return c.Claim == db.FrontLaneFront || c.Claim == db.FrontLaneLead
}

func (s *laneStore) FrontLaneTaken(_ context.Context, _ string, _ time.Time, _ int) (out []db.FrontLaneClaim, _ error) {
	s.eventsMu.Lock()
	defer s.eventsMu.Unlock()
	return slices.DeleteFunc(slices.Clone(s.claims), func(c db.FrontLaneClaim) bool { return !beside(c) }), nil
}

func (s *laneStore) TellFrontLane(_ context.Context, _, by string) (out []db.FrontLaneClaim, _ error) {
	s.eventsMu.Lock()
	defer s.eventsMu.Unlock()
	for i := range s.claims {
		if c := &s.claims[i]; beside(*c) && (c.ToldBy == "" || c.ToldBy == by) {
			c.ToldBy = by
			out = append(out, *c)
		}
	}
	return out, nil
}

func (s *laneStore) FrontLaneNotTold(_ context.Context, _, by string) error {
	s.eventsMu.Lock()
	defer s.eventsMu.Unlock()
	for i := range s.claims {
		if s.claims[i].ToldBy == by {
			s.claims[i].ToldBy = ""
		}
	}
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

func (s *laneStore) Feed(_ context.Context, conversation string, since time.Time, _ int) ([]db.FeedRow, error) {
	s.eventsMu.Lock()
	defer s.eventsMu.Unlock()
	return slices.DeleteFunc(slices.Clone(s.feed), func(r db.FeedRow) bool { return r.Conversation != conversation || !r.At.After(since) }), nil
}

func (s *laneStore) OpenTaskPlans(context.Context) ([]db.TaskPlanRow, error) { return nil, nil }

// laneHub reaches one computer and knows of another one that is away.
type laneHub struct {
	*backlogHub
	live *laneLive
}

// laneLive is what the apps were told of receipts, in order.
type laneLive struct {
	mu     sync.Mutex
	states []assistantwire.FrontLaneState
}

func (h laneHub) Broadcast(_ context.Context, b assistant.Broadcast) {
	var ev assistantwire.FeedEvent
	var body assistantwire.FeedNoticeBody
	if json.Unmarshal(b.Message, &ev) == nil && json.Unmarshal(ev.Item.Body, &body) == nil && body.FrontLane != nil && body.FrontLane.Lead != nil {
		h.live.mu.Lock()
		defer h.live.mu.Unlock()
		h.live.states = append(h.live.states, body.FrontLane.Lead.State)
	}
}

func (h laneHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistant.DeviceDevicesList {
		return json.RawMessage(`{"devices":[{"id":"server","online":true,"reachable":true},{"id":"away","online":false}]}`), nil
	}
	return h.backlogHub.DeviceCall(ctx, call)
}

const laneHome = "/home/u"

// laneDevices says where the computer keeps the conversations, which is what makes them Persona's.
type laneDevices struct{ autoReviewDevices }

func (d laneDevices) Summary(id string) (devicestate.Summary, bool) {
	s, ok := d.autoReviewDevices.Summary(id)
	s.Home = laneHome
	return s, ok
}

func (d laneDevices) List() []devicestate.Summary {
	list := d.autoReviewDevices.List()
	for i := range list {
		list[i].Home = laneHome
	}
	return list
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
	if strings.HasPrefix(msg.Text, "Only") {
		return modapi.OwnerMessageRoute{Outcome: modapi.OwnerMessageSteer, By: "model"}
	}
	route := modapi.OwnerMessageRoute{Outcome: modapi.OwnerMessageLeadTo, Lead: "lead-conv", By: "model"}
	if at := strings.Index(msg.Text, "Also"); at > 0 {
		route.Then = modapi.OwnerMessageThen{At: at, Outcome: modapi.OwnerMessageMain}
	}
	return route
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
		follows := map[string]any{"message-0003": "message-0002", "message-0006": "message-0005"}
		send := func(svc *assistant.Service, id, text string) map[string]any {
			t.Helper()
			out, err := svc.SendParams(t.Context(), assistant.SendParams{MachineID: "server", SessionID: "main-conv", Human: true, FrontLane: true,
				Params: map[string]any{"text": text, "client_msg_id": id, assistantwire.FrontLaneFollowsParam: follows[id]}})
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
		if out := send(svc, "message-0003", "How many are left?"); taken(out) || out[assistantwire.FrontLaneFollowsParam] != nil || out["text"] != "How many are left?" {
			t.Errorf("an idle conversation gets %v", out)
		}
		// What the idle conversation was given is its own, also when the retry finds it working.
		svc, asked = start(proto.StatusWorking)
		if taken(send(svc, "message-0003", "How many are left?")) || len(*asked) != 0 {
			t.Error("a message the conversation has was answered as well")
		}
		// A correction is the conversation's, in the turn that runs, and a retry of it is too. Other work waits.
		const interjects = "interject_background"
		for range 2 {
			if out := send(svc, "message-0005", "Only the first page"); taken(out) || out[interjects] != true || !strings.HasSuffix(out["text"].(string), "Only the first page") {
				t.Errorf("a correction goes out as %v", out)
			}
		}
		if out := send(svc, "message-0006", "and only its first line"); out[interjects] != true || len(*asked) != 1 {
			t.Errorf("the rest of it goes out as %v, and the front lane was asked %d times", out, len(*asked))
		}
		if out := send(svc, "message-0007", "Then the second page"); out[interjects] == true {
			t.Errorf("other work goes out as %v", out)
		}
		if len(answers()) != 1 {
			t.Errorf("a correction is in the feed: %+v", answers())
		}
		// A message that carried what was settled and did not go in leaves it to the next one.
		svc.ConversationSent(t.Context(), assistant.ConversationSent{MachineID: "server", SessionID: "main-conv", ClientMsgID: "message-0002", Outcome: assistantwire.ConversationFailed})
		if text, _ := send(svc, "message-0004", "And the one after")["text"].(string); strings.Count(text, "How many are left?") != 1 {
			t.Errorf("the next message goes out as %q", text)
		}
	})
}

// A message that belongs to a lead goes to that lead once, as the owner's own words, and its receipt follows it. Nothing
// of it reaches the main conversation but that it was handed on, or the whole words when the lead does not take them.
func TestFrontLaneHandsToLead(t *testing.T) {
	const words = "Please move the blue button"
	type world struct {
		svc      *assistant.Service
		hub      *backlogHub
		st       *laneStore
		live     *laneLive
		asked    *[]modapi.OwnerMessage
		start    func(main, lead string)
		sessions func(main, lead string)
	}
	run := func(name string, seed map[string]any, test func(t *testing.T, w *world)) {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := &world{st: &laneStore{backlogStore: newBacklogStore(false)}, hub: &backlogHub{}, live: &laneLive{}}
				settings := map[string]any{"machine_id": "server", "main": "main-conv", "leaders": []string{"lead-conv", "away-conv", "health-conv", "spent-conv"}, "front_lane": true}
				maps.Copy(settings, seed)
				w.st.seedSetting("assistant", settings)
				devices := &autoReviewHub{sessions: map[string][]proto.Session{}}
				rows := func(main, lead string) []proto.Session {
					list := []proto.Session{
						{SessionID: "main-conv", MachineID: "server", Assistant: true, Status: main},
						{SessionID: "lead-conv", MachineID: "server", Assistant: true, Status: lead, Title: "Website"},
						{SessionID: "away-conv", MachineID: "away", Assistant: true, Status: proto.StatusIdle, Title: "Away"},
						{SessionID: "health-conv", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Health", Space: "health"},
						{SessionID: "spent-conv", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Spent", TurnErrorKind: proto.TurnErrorUsageLimit},
					}
					for i := range list {
						list[i].Cwd = identity.StateDirOn(laneHome, "", identity.AssistantDirName("assistant"))
					}
					return list
				}
				w.sessions = func(main, lead string) {
					list := rows(main, lead)
					w.hub.mu.Lock()
					w.hub.sessions = list
					w.hub.mu.Unlock()
					devices.mu.Lock()
					devices.sessions["server"] = list
					devices.mu.Unlock()
					w.svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: list})
					synctest.Wait()
				}
				w.start = func(main, lead string) {
					w.asked = &[]modapi.OwnerMessage{}
					w.hub.sessions = rows(main, lead)
					w.svc = assistant.New(assistant.Options{Hub: laneHub{w.hub, w.live}, Modules: []modapi.Module{laneModule{new(sync.Mutex), w.asked}},
						Devices: laneDevices{autoReviewDevices{hub: devices}}, Store: func() assistant.Store { return w.st }})
					w.sessions(main, lead)
				}
				test(t, w)
			})
		})
	}
	send := func(t *testing.T, w *world, id, text, back string) map[string]any {
		t.Helper()
		params := map[string]any{"text": text, "client_msg_id": id}
		if back != "" {
			params[assistantwire.FrontLaneBackParam] = back
		}
		out, err := w.svc.SendParams(t.Context(), assistant.SendParams{MachineID: "server", SessionID: "main-conv", Human: true, FrontLane: true, Params: params})
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		return out
	}
	got := func(w *world, conversation, text string) (n int) {
		for _, s := range w.hub.snapshotSends() {
			if s.SessionID == conversation && strings.Contains(s.Text, text) {
				n++
			}
		}
		return n
	}
	receipt := func(t *testing.T, w *world) assistantwire.FrontLaneLead {
		t.Helper()
		rec := httptest.NewRecorder()
		w.svc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/conversations/main-conv/feed?since=1999-01-01T00:00:00Z", nil))
		var page struct {
			Items []assistantwire.FeedItem
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
			t.Fatalf("%v: %s", err, rec.Body)
		}
		var found []assistantwire.FrontLaneLead
		for _, it := range page.Items {
			var body assistantwire.FeedNoticeBody
			if json.Unmarshal(it.Body, &body) == nil && body.FrontLane != nil && body.FrontLane.Lead != nil && strings.Contains(body.Text, words) {
				found = append(found, *body.FrontLane.Lead)
			}
		}
		if len(found) != 1 {
			t.Fatalf("%d receipts: %s", len(found), rec.Body)
		}
		return found[0]
	}

	run("of two requests the lead has its own, and the conversation the other", nil, func(t *testing.T, w *world) {
		w.start(proto.StatusWorking, proto.StatusIdle)
		for i := range 3 {
			out := send(t, w, "message-0001", words+". Also book the dentist", "")
			text, _ := out["text"].(string)
			if out[assistantwire.FrontLaneTakenParam] != nil || !strings.HasSuffix(text, "\nAlso book the dentist") || strings.Count(text, words) != 1 || !strings.Contains(text, "Handed to: Website") {
				t.Errorf("try %d: the conversation gets %v", i, out)
			}
			if i == 1 {
				w.start(proto.StatusIdle, proto.StatusIdle)
			}
		}
		if got(w, "lead-conv", words) != 1 || got(w, "lead-conv", "dentist") != 0 {
			t.Errorf("sent: %+v", w.hub.snapshotSends())
		}
		if r := receipt(t, w); r.ID != "lead-conv" || r.State != assistantwire.FrontLaneHanded {
			t.Errorf("the receipt says %+v", r)
		}
	})
	run("a call asks who would take its words, and nothing else happens", nil, func(t *testing.T, w *world) {
		ask := func() string {
			rec := httptest.NewRecorder()
			w.svc.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/main-conv/front-lane", strings.NewReader(`{"text":"`+words+`"}`)))
			synctest.Wait()
			return strings.TrimSpace(rec.Body.String())
		}
		w.start(proto.StatusWorking, proto.StatusIdle)
		if got := ask(); got != `{"outcome":"route","lead":"lead-conv","machine_id":"server"}` {
			t.Errorf("the main conversation works, and the lane says %s", got)
		}
		if leads := (*w.asked)[0].Leads; len(leads) != 1 {
			t.Errorf("it may choose among %+v", leads)
		}
		w.sessions(proto.StatusIdle, proto.StatusIdle)
		if got := ask(); got != `{"outcome":"main"}` || len(*w.asked) != 1 {
			t.Errorf("the main conversation is idle, and the lane says %s, asking %d times", got, len(*w.asked))
		}
		if len(w.hub.snapshotSends()) != 0 || len(w.st.claims) != 0 || len(w.st.feed) != 0 {
			t.Errorf("asking did something: %+v %+v %+v", w.hub.snapshotSends(), w.st.claims, w.st.feed)
		}
	})
	run("with the switch off a call hears that it is the conversation's", map[string]any{"front_lane": false}, func(t *testing.T, w *world) {
		w.start(proto.StatusWorking, proto.StatusIdle)
		rec := httptest.NewRecorder()
		w.svc.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/main-conv/front-lane", strings.NewReader(`{"text":"`+words+`"}`)))
		if got := strings.TrimSpace(rec.Body.String()); got != `{"outcome":"main"}` || len(*w.asked) != 0 {
			t.Errorf("the lane says %s, asking %d times", got, len(*w.asked))
		}
	})
	run("an idle lead has it at once, and its result comes back", nil, func(t *testing.T, w *world) {
		w.start(proto.StatusWorking, proto.StatusIdle)
		for range 2 {
			if out := send(t, w, "message-0001", words, ""); out[assistantwire.FrontLaneTakenParam] != true {
				t.Fatalf("with the leads %+v the message goes out as %.200v", (*w.asked)[0].Leads, out)
			}
		}
		if leads := (*w.asked)[0].Leads; len(*w.asked) != 1 || len(leads) != 1 || leads[0].ID != "lead-conv" {
			t.Errorf("asked %d times, with the leads %+v: the others are away, in another space and out of their limit", len(*w.asked), leads)
		}
		if got(w, "lead-conv", words) != 1 || got(w, "main-conv", words) != 0 {
			t.Fatalf("sent: %+v", w.hub.snapshotSends())
		}
		if text := w.hub.snapshotSends()[0].Text; !strings.Contains(text, `kind="owner-request" message_id="message-0001"`) || !strings.Contains(text, "in the main conversation while it was working") {
			t.Errorf("the lead reads %s", text)
		}
		if r := receipt(t, w); r.ID != "lead-conv" || r.State != assistantwire.FrontLaneHanded {
			t.Errorf("the receipt says %+v", r)
		}
		// The next manager finds the main conversation idle, and the app tries again.
		w.start(proto.StatusIdle, proto.StatusIdle)
		if out := send(t, w, "message-0001", words, ""); out[assistantwire.FrontLaneTakenParam] != true || got(w, "lead-conv", words) != 1 {
			t.Errorf("after a restart the message goes out as %v, and the lead has it %d times", out, got(w, "lead-conv", words))
		}
		// The owner takes it back too late.
		if out := send(t, w, "message-0009", words, "message-0001"); out[assistantwire.FrontLaneTakenParam] != true {
			t.Errorf("the lead has it, and it goes to the main conversation as %v", out)
		}
		args, _ := json.Marshal(map[string]string{"id": "main-conv", "text": "The button is up now."})
		if res := w.svc.Tool(t.Context(), assistant.ToolCall{MachineID: "server", SessionID: "lead-conv", Name: "conversation_send", Arguments: args}); res.IsError {
			t.Fatalf("%+v", res)
		}
		synctest.Wait()
		if r := receipt(t, w); got(w, "main-conv", "The button is up now.") != 1 || r.State != assistantwire.FrontLaneAnswered {
			t.Errorf("the result came back %d times, and the receipt says %+v", got(w, "main-conv", "The button is up now."), r)
		}
		if got := slices.Compact(w.live.states); !slices.Equal(got, []assistantwire.FrontLaneState{assistantwire.FrontLaneWaiting, assistantwire.FrontLaneHanded, assistantwire.FrontLaneAnswered}) {
			t.Errorf("the apps were told %q", got)
		}
		if text, _ := send(t, w, "message-0002", "Thanks", "")["text"].(string); !strings.Contains(text, words) || !strings.Contains(text, "Handed to: Website") || !strings.HasSuffix(text, "Thanks") {
			t.Errorf("the main conversation is told %q", text)
		}
	})
	run("a busy lead gets it after its turn, and a restart does not lose it", nil, func(t *testing.T, w *world) {
		w.start(proto.StatusWorking, proto.StatusWorking)
		send(t, w, "message-0001", words, "")
		if r := receipt(t, w); got(w, "lead-conv", words) != 0 || r.State != assistantwire.FrontLaneWaiting || r.Waits != assistantwire.FrontLaneBusy {
			t.Fatalf("the busy lead has it %d times, and the receipt says %+v", got(w, "lead-conv", words), r)
		}
		w.start(proto.StatusIdle, proto.StatusWorking)
		w.sessions(proto.StatusIdle, proto.StatusIdle)
		<-time.After(time.Hour)
		synctest.Wait()
		if r := receipt(t, w); got(w, "lead-conv", words) != 1 || got(w, "main-conv", words) != 0 || r.State != assistantwire.FrontLaneHanded {
			t.Errorf("the lead has it %d times and the main conversation %d, and the receipt says %+v", got(w, "lead-conv", words), got(w, "main-conv", words), r)
		}
	})
	run("taken back before a busy lead has it", nil, func(t *testing.T, w *world) {
		w.start(proto.StatusWorking, proto.StatusWorking)
		send(t, w, "message-0001", words, "")
		out := send(t, w, "message-0009", words, "message-0001")
		if text, _ := out["text"].(string); text != words || out[assistantwire.FrontLaneTakenParam] != nil || out[assistantwire.FrontLaneBackParam] != nil {
			t.Fatalf("the message goes back as %v", out)
		}
		w.sessions(proto.StatusWorking, proto.StatusIdle)
		if r := receipt(t, w); got(w, "lead-conv", words) != 0 || r.State != assistantwire.FrontLaneReturned {
			t.Errorf("the lead has it %d times, and the receipt says %+v", got(w, "lead-conv", words), r)
		}
	})
	run("a lead that refuses it gives the main conversation the whole words", nil, func(t *testing.T, w *world) {
		w.start(proto.StatusWorking, proto.StatusIdle)
		long := words + " " + strings.Repeat("and then the next one ", 20) + "to the end."
		w.hub.sendError = func(once string) error {
			if strings.HasPrefix(once, "handover_front_") {
				return &rpc.Error{Code: "channel_required", Message: "no", Data: json.RawMessage(`{"delivered":"none","retryable":false}`)}
			}
			return nil
		}
		send(t, w, "message-0001", long, "")
		w.sessions(proto.StatusIdle, proto.StatusIdle)
		<-time.After(25 * time.Hour)
		synctest.Wait()
		if r := receipt(t, w); got(w, "main-conv", long) != 1 || r.State != assistantwire.FrontLaneRefused {
			t.Errorf("the main conversation has it %d times, and the receipt says %+v", got(w, "main-conv", long), r)
		}
	})
	run("a policy against sending to leads", map[string]any{"dispatch_policy": map[string]any{"rules": []map[string]any{{"conversation_class": "main", "deny": []string{"send_to_leader"}}}}}, func(t *testing.T, w *world) {
		w.start(proto.StatusWorking, proto.StatusIdle)
		if out := send(t, w, "message-0001", words, ""); out["text"] != words || len((*w.asked)[0].Leads) != 0 || got(w, "lead-conv", words) != 0 {
			t.Errorf("the message goes out as %v, with the leads %+v", out, (*w.asked)[0].Leads)
		}
	})
}
