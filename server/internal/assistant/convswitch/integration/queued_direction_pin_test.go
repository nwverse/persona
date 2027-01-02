package integration_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// A message that waited in the switch queue runs on the direction lead's pin, as one sent directly does (#52969): chat is a
// switched lead, another message waits there already, and the one its owner types goes behind it. The default is claude.
func TestQueuedMessageRunsOnTheDirectionPin(t *testing.T) {
	pin := assistantwire.ModelDirectionPin{DirectionID: "chat", Provider: "launcher.claude-work", Model: "claude-pinned", Effort: "high"}
	codexPin := assistantwire.ModelDirectionPin{DirectionID: "chat", Provider: "launcher.codex-work", Model: "gpt-pinned"}
	for name, tc := range map[string]struct {
		launcher, engine, model string // the active segment's
		pin                     assistantwire.ModelDirectionPin
		unlisted                bool   // the computer does not list the pinned launcher
		first                   bool   // it is the segment's first input: the switch is not over before it is in
		asked                   string // the launcher the message names
		want, wantModel         string
		direct                  string // where one sent directly goes, when that is not want
	}{
		"the segment's launcher was deleted":     {launcher: "gw", engine: "claude", pin: pin, want: "claude-work", wantModel: "claude-pinned"},
		"the segment's launcher runs":            {launcher: "claude", engine: "claude", pin: pin, want: "claude-work", wantModel: "claude-pinned"},
		"the first input of a switch":            {launcher: "claude", engine: "claude", pin: pin, first: true, want: "claude-work", wantModel: "claude-pinned"},
		"a Codex segment":                        {launcher: "codex", engine: "codex", pin: codexPin, want: "codex-work", wantModel: "gpt-pinned"},
		"the first input of a switch to Codex":   {launcher: "codex", engine: "codex", pin: codexPin, first: true, want: "codex", direct: "codex-work"}, // its thread can't move yet
		"no pin":                                 {launcher: "gw", engine: "claude", want: "claude"},
		"a pin the computer does not list":       {launcher: "gw", engine: "claude", pin: pin, unlisted: true, want: "claude"},
		"another agent's pin":                    {launcher: "gw", engine: "claude", pin: codexPin, want: "claude"},
		"the segment has a model of its own":     {launcher: "claude", engine: "claude", model: "claude-own", pin: pin, want: "claude", wantModel: "claude-own"},
		"the message names a launcher":           {launcher: "claude", engine: "claude", pin: pin, asked: "claude", want: "claude"},
		"the message names another launcher too": {launcher: "claude-work", engine: "claude", pin: assistantwire.ModelDirectionPin{DirectionID: "chat", Provider: "launcher.claude"}, asked: "claude-work", want: "claude-work"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			r := newQueuedPinRig(t, tc.launcher, tc.engine, tc.model, tc.pin, tc.unlisted, tc.first)

			message := map[string]any{"text": "typed", "client_msg_id": "typed"}
			if tc.asked != "" {
				message["launcher"] = tc.asked
			}
			typed, err := r.SendParams(ctx, assistant.SendParams{MachineID: "server", SessionID: "chat", Params: message})
			must(t, err)
			direct := tc.want
			if tc.direct != "" {
				direct = tc.direct
			}
			if typed["launcher"] != direct {
				t.Fatalf("sent directly it goes to %v, want %s", typed["launcher"], direct)
			}
			if !tc.first {
				r.waits(t, "earlier")
			}
			typed["session_id"] = "chat"
			var reply struct{ Queued bool }
			must(t, r.Call(ctx, "server", assistant.DeviceAssistantSend, typed, &reply))
			if !reply.Queued {
				t.Fatal("the message did not wait in the queue")
			}
			startServiceLoops(t, r.relayRig)
			r.settle(t, "the message leaves the queue", func() bool { return r.sentAs("typed") != nil })
			p := r.sentAs("typed")
			if model, _ := p["model"].(string); p["launcher"] != tc.want || model != tc.wantModel {
				t.Fatalf("it runs on %v with model %q, want %s with %q", p["launcher"], model, tc.want, tc.wantModel)
			}
			if effort, _ := p["effort"].(string); tc.want == "claude-work" && tc.asked == "" && effort != "high" || p["session_id"] != "active" {
				t.Fatalf("sent with effort %q to %v, want the pin's effort and the active segment", effort, p["session_id"])
			}
			if p["permission_mode"] != typed["permission_mode"] {
				t.Fatalf("sent with permission mode %v, directly %v", p["permission_mode"], typed["permission_mode"])
			}
			if _, leaked := p["model_named"]; leaked {
				t.Fatalf("the computer was sent the manager's own mark: %v", p)
			}
		})
	}
}

// A message relayed to the lead goes to the same launcher whether it waited in the switch queue or not: the segment's, and
// the pin only once the segment's was deleted (models.Relay).
func TestQueuedRelayRunsWhereADirectOneDoes(t *testing.T) {
	pin := assistantwire.ModelDirectionPin{DirectionID: "chat", Provider: "launcher.claude-work", Model: "claude-pinned", Effort: "high"}
	codexPin := assistantwire.ModelDirectionPin{DirectionID: "chat", Provider: "launcher.codex-work", Model: "gpt-pinned"}
	for name, tc := range map[string]struct {
		launcher, engine string // the active segment's
		pin              assistantwire.ModelDirectionPin
		first            bool // it is the segment's first input, which always waits
		deleted          bool // the segment's launcher is deleted while the message waits
		want, wantModel  string
	}{
		"the segment's launcher runs":                {launcher: "claude", engine: "claude", pin: pin, want: "claude"},
		"a Codex segment":                            {launcher: "codex", engine: "codex", pin: codexPin, want: "codex"},
		"the first input of a switch":                {launcher: "claude", engine: "claude", pin: pin, first: true, want: "claude"},
		"the segment's launcher was deleted":         {launcher: "gw", engine: "claude", pin: pin, want: "claude-work", wantModel: "claude-pinned"},
		"the segment's launcher is deleted meantime": {launcher: "gw", engine: "claude", pin: pin, deleted: true, want: "claude-work", wantModel: "claude-pinned"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newQueuedPinRig(t, tc.launcher, tc.engine, "", tc.pin, false, tc.first)
			if tc.deleted { // not yet
				must(t, r.mem.PutSetting(t.Context(), models.LaunchersManagedKey, []models.StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{Name: tc.launcher, Agent: tc.engine}}}))
			}
			runsOn := func(how string, p map[string]any) {
				t.Helper()
				if model, _ := p["model"].(string); p["launcher"] != tc.want || model != tc.wantModel {
					t.Fatalf("%s it runs on %v with model %q, want %s with %q", how, p["launcher"], model, tc.want, tc.wantModel)
				}
			}
			if !tc.first {
				r.waits(t, "earlier")
			}
			if res := r.relay(t, "these words waited"); res.IsError || r.sentWith("these words waited") != nil {
				t.Fatalf("relayed: %+v, sent %v, want it to wait in the queue", res, r.sentWith("these words waited"))
			}
			if tc.deleted {
				must(t, r.mem.PutSetting(t.Context(), models.LaunchersManagedKey, []models.StoredLauncher{}))
				must(t, r.mem.PutSetting(t.Context(), "launchers.removed", []map[string]any{{"name": tc.launcher, "at": time.Now()}}))
			}
			r.start() // again: what the queue has not kept is gone
			startServiceLoops(t, r.relayRig)
			r.settle(t, "the relayed message leaves the queue", func() bool { return r.sentWith("these words waited") != nil })
			p := r.sentWith("these words waited")
			if _, leaked := p["relayed"]; leaked {
				t.Fatalf("the computer was sent the manager's own mark: %v", p)
			}
			runsOn("after the queue", p)

			r = newQueuedPinRig(t, tc.launcher, tc.engine, "", tc.pin, false, false)
			if res := r.relay(t, "these words went in"); res.IsError || r.sentWith("these words went in") == nil {
				t.Fatalf("relayed: %+v, want it sent directly", res)
			}
			runsOn("sent directly", r.sentWith("these words went in"))
		})
	}
}

// A message whose origin the queue does not know runs on the segment, never on the pin: one that a manager from before the
// pin was asked for here left waiting, which may be a relay or name its launcher, and one sent without a launcher resolved for it.
func TestQueuedMessageOfUnknownOriginStaysOnTheSegment(t *testing.T) {
	pin := assistantwire.ModelDirectionPin{DirectionID: "chat", Provider: "launcher.claude-work", Model: "claude-pinned", Effort: "high"}
	codexPin := assistantwire.ModelDirectionPin{DirectionID: "chat", Provider: "launcher.codex-work", Model: "gpt-pinned"}
	for name, tc := range map[string]struct {
		launcher, engine string // the active segment's
		pin              assistantwire.ModelDirectionPin
		first            bool
		older            string // the row an older manager left, as it wrote it
		want             string
	}{
		"an older manager's message": {launcher: "claude", engine: "claude", pin: pin, want: "claude",
			older: `{"method":"assistant.send","params":{"text":"kept","client_msg_id":"kept","launcher":"claude","model":"","permission_mode":"acceptEdits"}}`},
		"an older manager's relay": {launcher: "claude", engine: "claude", pin: pin, first: true, want: "claude",
			older: `{"method":"assistant.send","params":{"text":"kept","client_msg_id":"kept","once_id":"kept","message_source":{"kind":"conversation"}}}`},
		"an older manager's named model": {launcher: "codex", engine: "codex", pin: codexPin, want: "codex",
			older: `{"method":"assistant.send","params":{"text":"kept","client_msg_id":"kept","launcher":"codex","model":"gpt-named"}}`},
		"an older manager's, the segment's launcher deleted": {launcher: "gw", engine: "claude", pin: pin, want: "claude", // the default
			older: `{"method":"assistant.send","params":{"text":"kept","client_msg_id":"kept","launcher":"gw"}}`},
		"no launcher resolved for it": {launcher: "claude", engine: "claude", pin: pin, want: "claude"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newQueuedPinRig(t, tc.launcher, tc.engine, "", tc.pin, false, tc.first)
			if tc.older != "" {
				must(t, r.mem.EnqueueConversationInput(t.Context(), "server", "chat", "kept", 2, json.RawMessage(tc.older)))
				r.start() // the manager that came after
			} else {
				r.waits(t, "earlier")
				var reply struct{ Queued bool }
				must(t, r.Call(t.Context(), "server", assistant.DeviceAssistantSend, map[string]any{"session_id": "chat", "text": "kept", "client_msg_id": "kept"}, &reply))
				if !reply.Queued {
					t.Fatal("the message did not wait in the queue")
				}
			}
			startServiceLoops(t, r.relayRig)
			r.settle(t, "the message leaves the queue", func() bool { return r.sentAs("kept") != nil })
			p := r.sentAs("kept")
			if model, _ := p["model"].(string); p["launcher"] != tc.want || model != "" || p["session_id"] != "active" {
				t.Fatalf("it runs on %v with model %q in %v, want %s with its own in the active segment", p["launcher"], model, p["session_id"], tc.want)
			}
		})
	}
}

// The wake for a reaction takes its launcher as a relayed message does, sent directly or from the queue: the segment's, and
// the pin only once the segment's was deleted.
func TestReactionWakeRunsWhereARelayDoes(t *testing.T) {
	pin := assistantwire.ModelDirectionPin{DirectionID: "chat", Provider: "launcher.claude-work", Model: "claude-pinned", Effort: "high"}
	for name, tc := range map[string]struct {
		launcher        string // the active segment's
		pin             assistantwire.ModelDirectionPin
		want, wantModel string
	}{
		"the segment's launcher runs":                {launcher: "claude", pin: pin, want: "claude"},
		"the segment's launcher was deleted":         {launcher: "gw", pin: pin, want: "claude-work", wantModel: "claude-pinned"},
		"the segment's launcher was deleted, no pin": {launcher: "gw", want: "claude"}, // the default
	} {
		for how, queued := range map[string]bool{"sent directly": false, "from the queue": true} {
			t.Run(name+", "+how, func(t *testing.T) {
				r := newQueuedPinRig(t, tc.launcher, "claude", "", tc.pin, false, queued) // a segment's first input always waits
				r.store = &reactedStore{switchHealthMemStore: r.mem}
				r.start()
				startServiceLoops(t, r.relayRig)
				r.settle(t, "the computer is sent the wake", func() bool { return r.sentWith("Owner reacted") != nil })
				p := r.sentWith("Owner reacted")
				if model, _ := p["model"].(string); p["launcher"] != tc.want || model != tc.wantModel || p["session_id"] != "active" {
					t.Fatalf("it runs on %v with model %q in %v, want %s with %q in the active segment", p["launcher"], model, p["session_id"], tc.want, tc.wantModel)
				}
				if _, leaked := p[models.NamedModelParam]; leaked {
					t.Fatalf("the computer was sent the manager's own mark: %v", p)
				}
			})
		}
	}
}

// reactedStore has one reaction of the owner's in chat, to wake it for.
type reactedStore struct {
	*switchHealthMemStore
	claimed atomic.Bool
}

func (s *reactedStore) ClaimReaction(context.Context, string, string, string, bool) (db.ReactionLease, error) {
	if s.claimed.Swap(true) {
		return db.ReactionLease{}, nil
	}
	return db.ReactionLease{Machine: "server", Session: "chat", History: "h", Item: "m", Key: "ok", Token: "t", Revision: 1}, nil
}

func (*reactedStore) Reactions(context.Context, string, string, string, []string) (db.ReactionPage, error) {
	return db.ReactionPage{}, nil
}

func (*reactedStore) WriteReaction(context.Context, string, string, db.ReactionWrite) (db.ReactionResult, error) {
	return db.ReactionResult{}, nil
}

func (*reactedStore) StartReaction(context.Context, db.ReactionLease, string, string, string) error {
	return nil
}
func (*reactedStore) PromoteReaction(context.Context, string, string) error { return nil }
func (*reactedStore) ConfirmReaction(context.Context, string, string, string, string) error {
	return nil
}

func (*reactedStore) ReactionCarry(context.Context, string, string, string) (string, error) {
	return "", nil
}
func (*reactedStore) ExpireReactionReceipts(context.Context) error { return nil }
func (*reactedStore) ReactionNotSent(context.Context, string, string, string, string) error {
	return nil
}

func (*reactedStore) ReactionInvalidations(context.Context) ([]db.ReactionInvalidation, error) {
	return nil, nil
}

func (*reactedStore) UnconfirmedReactions(context.Context) ([]db.ReactionTurn, error) {
	return nil, nil
}

// queuedPinRig is relayRig with chat alone, in memory: a switched lead with the given active segment and direction pin.
type queuedPinRig struct {
	*relayRig
	mem   *switchHealthMemStore
	gotMu sync.Mutex
	got   map[string]map[string]any // what the computer was sent, by message
}

func newQueuedPinRig(t *testing.T, launcher, engine, model string, pin assistantwire.ModelDirectionPin, unlisted, first bool) *queuedPinRig {
	t.Helper()
	ctx, st := t.Context(), newSwitchHealthMemStore()
	pins := map[string]assistantwire.ModelDirectionPin{}
	if pin.Provider != "" {
		pins["chat"] = pin
	}
	opted := []proto.DiscoveredOptInEntry{{Machine: "server", Source: "zshrc", Launcher: "claude-work", Enabled: true}, {Machine: "server", Source: "zshrc", Launcher: "codex-work", Enabled: true}}
	for key, v := range map[string]any{
		settings.ProfileKey:                map[string]any{"machine_id": "server", "main": "main-chat", "main_machine_id": "server", "leaders": []string{"chat"}},
		"launchers.removed":                []map[string]any{{"name": "gw", "at": time.Now()}},
		models.DiscoveredOptInKey:          map[string]any{"version": 1, "initialized": true, "enabled": opted},
		models.LaunchersManagedKey:         []models.StoredLauncher{},
		models.ModelRecordKey("assistant"): models.ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher.claude"}},
		models.DirectionPinsKey:            pins,
	} {
		must(t, st.PutSetting(ctx, key, v))
	}
	conv := switchedAliasRoot("server")
	conv.Segments[1].Launcher, conv.Segments[1].Engine, conv.Segments[1].Model, conv.Segments[1].PermissionMode = launcher, engine, model, "acceptEdits"
	if first {
		conv.Switch = &db.ConversationSwitch{OperationID: "change", ExpectedEpoch: 1, SourceSegment: "first", TargetSegment: "second", Phase: "active", Request: json.RawMessage(`{}`)}
		st.handoffs["change"] = json.RawMessage(`{}`)
	}
	st.putConv(conv)

	hub := newHandoffTestHub()
	hub.launchers = hub.launchers[:0]
	for name, agent := range map[string]string{"claude": "claude", "claude-work": "claude", "codex": "codex", "codex-work": "codex"} {
		if unlisted && name == "claude-work" {
			continue
		}
		source := "builtin"
		if name != agent {
			source = "zshrc"
		}
		hub.launchers = append(hub.launchers, proto.Launcher{Name: name, Source: source, Agent: agent, Assistant: true, SupervisionPolicy: true})
		hub.engines[name] = agent
	}
	r := &queuedPinRig{mem: st, got: map[string]map[string]any{}}
	r.relayRig = &relayRig{store: st, hub: &relaySendHub{handoffTestHub: hub, drops: func(c assistant.DeviceCall) error {
		if c.Method == assistant.DeviceAssistantSend {
			var p map[string]any
			_ = json.Unmarshal(c.Params, &p)
			r.gotMu.Lock()
			defer r.gotMu.Unlock()
			id, _ := p["client_msg_id"].(string)
			r.got[id] = p
		}
		return nil
	}}, devs: &lookupTestDevices{Devices: devices.New(devices.Options{}), rows: map[string][]proto.Session{}}}
	rows := r.status(proto.StatusIdle) // the devices' own rows
	for i := range rows {
		if row := &rows[i]; row.SessionID == "chat" || row.SessionID == "active" {
			row.Agent, row.Launcher = proto.AssistantEngineKind(engine), launcher
			hub.sessions[[2]string{"server", row.SessionID}] = *row
		}
	}
	r.start()
	return r
}

// waits puts message id in chat's queue.
func (r *queuedPinRig) waits(t *testing.T, id string) {
	t.Helper()
	payload, _ := json.Marshal(map[string]any{"method": assistant.DeviceAssistantSend, "params": map[string]any{"text": id, "client_msg_id": id}})
	must(t, r.mem.EnqueueConversationInput(t.Context(), "server", "chat", id, 2, payload))
}

// sentAs is what the computer was sent as message id, nil before that.
func (r *queuedPinRig) sentAs(id string) map[string]any {
	r.gotMu.Lock()
	defer r.gotMu.Unlock()
	return r.got[id]
}

// sentWith is what the computer was sent with words, nil before that.
func (r *queuedPinRig) sentWith(words string) map[string]any {
	r.gotMu.Lock()
	defer r.gotMu.Unlock()
	for _, p := range r.got {
		if text, _ := p["text"].(string); strings.Contains(text, words) {
			return p
		}
	}
	return nil
}
