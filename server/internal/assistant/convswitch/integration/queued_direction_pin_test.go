package integration_test

import (
	"encoding/json"
	"sync"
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
			ctx, st := t.Context(), newSwitchHealthMemStore()
			pins := map[string]assistantwire.ModelDirectionPin{}
			if tc.pin.Provider != "" {
				pins["chat"] = tc.pin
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
			conv.Segments[1].Launcher, conv.Segments[1].Engine, conv.Segments[1].Model, conv.Segments[1].PermissionMode = tc.launcher, tc.engine, tc.model, "acceptEdits"
			if tc.first {
				conv.Switch = &db.ConversationSwitch{OperationID: "change", ExpectedEpoch: 1, SourceSegment: "first", TargetSegment: "second", Phase: "active", Request: json.RawMessage(`{}`)}
				st.handoffs["change"] = json.RawMessage(`{}`)
			}
			st.putConv(conv)

			hub := newHandoffTestHub()
			hub.launchers = hub.launchers[:0]
			for launcher, agent := range map[string]string{"claude": "claude", "claude-work": "claude", "codex": "codex", "codex-work": "codex"} {
				if tc.unlisted && launcher == "claude-work" {
					continue
				}
				source := "builtin"
				if launcher != agent {
					source = "zshrc"
				}
				hub.launchers = append(hub.launchers, proto.Launcher{Name: launcher, Source: source, Agent: agent, Assistant: true, SupervisionPolicy: true})
				hub.engines[launcher] = agent
			}
			var mu sync.Mutex
			got := map[string]map[string]any{} // what the computer was sent, by message
			r := &relayRig{store: st, hub: &relaySendHub{handoffTestHub: hub, drops: func(c assistant.DeviceCall) error {
				if c.Method == assistant.DeviceAssistantSend {
					var p map[string]any
					_ = json.Unmarshal(c.Params, &p)
					mu.Lock()
					defer mu.Unlock()
					id, _ := p["client_msg_id"].(string)
					got[id] = p
				}
				return nil
			}}, devs: &lookupTestDevices{Devices: devices.New(devices.Options{}), rows: map[string][]proto.Session{}}}
			r.status(proto.StatusIdle)
			r.start()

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
				must(t, st.EnqueueConversationInput(ctx, "server", "chat", "earlier", 2, json.RawMessage(`{"method":"assistant.send","params":{"text":"earlier","client_msg_id":"earlier"}}`)))
			}
			typed["session_id"] = "chat"
			var reply struct{ Queued bool }
			must(t, r.Call(ctx, "server", assistant.DeviceAssistantSend, typed, &reply))
			if !reply.Queued {
				t.Fatal("the message did not wait in the queue")
			}
			startServiceLoops(t, r)
			sent := func() map[string]any {
				mu.Lock()
				defer mu.Unlock()
				return got["typed"]
			}
			r.settle(t, "the message leaves the queue", func() bool { return sent() != nil })
			p := sent()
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
