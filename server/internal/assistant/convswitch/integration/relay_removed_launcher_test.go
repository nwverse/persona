package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// relaySendHub is the handoff tests' hub, which keeps the messages its computer was sent and what the owner was told.
type relaySendHub struct {
	*handoffTestHub
	mu     sync.Mutex
	sends  []sentRelay
	pushes []assistantwire.Notification
}

type sentRelay struct {
	SessionID string `json:"session_id"`
	Launcher  string `json:"launcher"`
	Model     string `json:"model"`
	Text      string `json:"text"`
}

func (h *relaySendHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method != assistant.DeviceAssistantSend {
		return h.handoffTestHub.DeviceCall(ctx, p)
	}
	var sent sentRelay
	if err := json.Unmarshal(p.Params, &sent); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sends = append(h.sends, sent)
	return json.Marshal(map[string]any{"session_id": sent.SessionID})
}

func (h *relaySendHub) NotifyRequest(_ context.Context, r assistant.NotifyRequest) (assistant.NotifyResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pushes = append(h.pushes, r.Notification)
	return assistant.NotifyResult{OK: true}, nil
}

// sentTo is what session was sent, and how many times the owner was told that messages are held.
func (h *relaySendHub) sentTo(session string) (sent []sentRelay, told int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, s := range h.sends {
		if s.SessionID == session {
			sent = append(sent, s)
		}
	}
	for _, n := range h.pushes {
		if strings.HasPrefix(n.ID, "relay_setup_") {
			told++
		}
	}
	return sent, told
}

type relaySendDevices struct {
	*lookupTestDevices
	hub *relaySendHub
}

func (d relaySendDevices) CallNode(ctx context.Context, machine, method string, params json.RawMessage) (json.RawMessage, error) {
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: machine, Method: method, Params: params})
}

// relayRig has conversation "chat" on "server", switched to gateway gw, which was deleted since, and "main-chat", which
// writes to it. The conversation is a direction lead, so it follows the default; profile is the gateway's private one.
type relayRig struct {
	*assistant.Service
	st   *db.DB
	hub  *relaySendHub
	devs *lookupTestDevices

	mu    sync.Mutex
	ahead time.Duration
	tries int // refused tries of a message to chat
}

func newRelayRig(t *testing.T, engine, profile, def string, substitutes []string, pin *assistantwire.ModelDirectionPin) *relayRig {
	t.Helper()
	ctx := t.Context()
	r := &relayRig{hub: &relaySendHub{handoffTestHub: newHandoffTestHub()}}
	r.st, _, _ = pooltest.OpenObserved(t, pooltest.Migrated(t, db.ManagerSet, true))
	must(t, r.st.PutSetting(ctx, settings.ProfileKey, map[string]any{"machine_id": "server", "main": "main-chat", "main_machine_id": "server", "leaders": []string{"chat"}}))
	r.setDefault(t, def, 1)
	must(t, r.st.PutSetting(ctx, models.LaunchersManagedKey, []models.StoredLauncher{}))
	must(t, r.st.PutSetting(ctx, "launchers.removed", []map[string]any{{"name": "gw", "at": time.Now(), "profile": profile}}))
	if pin != nil {
		pin.DirectionID = "chat"
		must(t, r.st.PutSetting(ctx, models.DirectionPinsKey, map[string]assistantwire.ModelDirectionPin{"chat": *pin}))
	}
	must(t, r.st.AdoptConversation(ctx, "server", "chat", "first", "claude", "h-one"))
	must(t, r.st.BeginConversationSwitch(ctx, "server", "chat", db.ConversationSwitch{OperationID: "op", ExpectedEpoch: 1, SourceSegment: "first", Request: json.RawMessage(`{}`)}))
	must(t, r.st.PrepareConversationSegment(ctx, "server", "chat", "op", logwire.Segment{ID: "second", MachineID: "server", SessionID: "active", Engine: engine, SourceHistory: "h-two", Launcher: "gw"}, db.SegmentRoute{}, 0))
	must(t, r.st.ActivateConversationSegment(ctx, "server", "chat", "op", 1))
	must(t, r.st.ResolveConversationSwitch(ctx, "server", "chat", "op", "accepted", ""))

	r.devs = &lookupTestDevices{Devices: devices.New(devices.Options{}), rows: map[string][]proto.Session{}}
	r.status(proto.StatusWorking)
	r.Service = assistant.New(assistant.Options{Hub: recoveryRelayHub{r.hub, map[string][]string{"gw": substitutes}}, Devices: relaySendDevices{r.devs, r.hub},
		Store: func() assistant.Store { return r.st }, Modules: []modapi.Module{},
		Logf: func(format string, args ...any) {
			if line := fmt.Sprintf(format, args...); strings.HasPrefix(line, "relay to chat: ") && strings.Contains(line, "gw") {
				r.mu.Lock()
				r.tries++
				r.mu.Unlock()
			}
		},
		RelayNow: func() time.Time {
			r.mu.Lock()
			defer r.mu.Unlock()
			return time.Now().Add(r.ahead)
		}})
	return r
}

type recoveryRelayHub struct {
	*relaySendHub
	substitutes map[string][]string
}

func (h recoveryRelayHub) Hello(ctx context.Context) (assistant.Hello, error) {
	v, err := h.relaySendHub.Hello(ctx)
	v.Models.LauncherRecovery = map[string]assistantwire.LauncherRecovery{"server": {Fallbacks: h.substitutes}}
	return v, err
}

func (r *relayRig) setDefault(t *testing.T, launcher string, revision int64) {
	t.Helper()
	must(t, r.st.PutSetting(t.Context(), models.ModelRecordKey("assistant"), models.ModelRecord{Revision: revision, Binding: assistantwire.ModelBinding{Provider: "launcher." + launcher}}))
}

// status is what the computer says of its sessions from now on; chat has it.
func (r *relayRig) status(chat string) []proto.Session {
	var rows []proto.Session
	for id, status := range map[string]string{"main-chat": proto.StatusIdle, "chat": chat, "active": chat} {
		rows = append(rows, proto.Session{MachineID: "server", SessionID: id, Cwd: "/home/user/.persona/assistant", Assistant: true, Agent: "claude", Launcher: "claude", Status: status, Rev: 1})
	}
	r.devs.mu.Lock()
	r.devs.rows["server"] = rows
	r.devs.mu.Unlock()
	r.hub.handoffTestHub.mu.Lock()
	defer r.hub.handoffTestHub.mu.Unlock()
	for _, row := range rows {
		r.hub.sessions[[2]string{"server", row.SessionID}] = row
	}
	return rows
}

// idle has the computer say that chat is idle, after any gap between two tries.
func (r *relayRig) idle(t *testing.T) {
	r.mu.Lock()
	r.ahead += 2 * time.Hour
	r.mu.Unlock()
	r.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: r.status(proto.StatusIdle)})
}

func (r *relayRig) relay(t *testing.T, text string) proto.ToolResult {
	raw, _ := json.Marshal(map[string]any{"id": "chat", "text": text})
	return r.Tool(t.Context(), assistant.ToolCall{MachineID: "server", SessionID: "main-chat", Name: "conversation_send", Arguments: raw})
}

func (r *relayRig) settle(t *testing.T, what string, ok func() bool) {
	t.Helper()
	look := time.NewTicker(20 * time.Millisecond)
	defer look.Stop()
	for timeout := time.After(20 * time.Second); !ok(); {
		select {
		case <-look.C:
		case <-timeout:
			sent, told := r.hub.sentTo("active")
			toSender, _ := r.hub.sentTo("main-chat")
			t.Fatalf("%s: chat was sent %+v, its sender %+v, the owner told %d times", what, sent, toSender, told)
		}
	}
}

// What another conversation sends there runs on what the owner's own message would run on, or is refused as that one is.
func TestRelayAfterItsGatewayIsDeletedGoesWhereATypedMessageGoes(t *testing.T) {
	for name, tc := range map[string]struct {
		engine, profile, def string
		substitutes          []string
		pin                  *assistantwire.ModelDirectionPin
		want                 string // "" for a refusal
	}{
		"the default":                     {engine: "claude", profile: "key", def: "claude", want: "claude"},
		"the default before a substitute": {engine: "claude", profile: "key", def: "claude", substitutes: []string{"claude-work"}, want: "claude"},
		"a substitute":                    {engine: "claude", def: "codex", substitutes: []string{"claude-work"}, want: "claude-work"},
		"an engine of a runtime":          {engine: "agy|runtime:agy", def: "agy", want: "agy"},
		"its pin":                         {engine: "claude", def: "codex", pin: &assistantwire.ModelDirectionPin{Provider: "launcher.claude-work"}, want: "claude-work"},
		"the default, its pin is another agent's": {engine: "claude", profile: "key", def: "claude", pin: &assistantwire.ModelDirectionPin{Provider: "launcher.codex"}, want: "claude"},
		"nothing": {engine: "claude", profile: "key", def: "codex", substitutes: []string{"codex"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRelayRig(t, tc.engine, tc.profile, tc.def, tc.substitutes, tc.pin)
			typed, err := r.SendParams(t.Context(), assistant.SendParams{MachineID: "server", SessionID: "chat", Params: map[string]any{"text": "typed"}})
			if launcher, _ := typed["launcher"].(string); err == nil && launcher != tc.want || err != nil && tc.want != "" {
				t.Fatalf("a typed message goes to %v (%v), want %q", typed["launcher"], err, tc.want)
			}
			r.status(proto.StatusIdle)
			res := r.relay(t, "relayed")
			sent, _ := r.hub.sentTo("active")
			if tc.want == "" {
				if !res.IsError || len(sent) != 0 {
					t.Fatalf("relayed: %+v, sent %+v, want a refusal", res, sent)
				}
				return
			}
			model, _ := typed["model"].(string)
			if res.IsError || len(sent) != 1 || sent[0].Launcher != tc.want || sent[0].Model != model {
				t.Fatalf("relayed: %+v, sent %+v, want it on %s with model %q", res, sent, tc.want, model)
			}
		})
	}
}

// A message from another conversation waits there while nothing can go on with the conversation: the owner and the sender are
// told, once each, however many messages wait and however often they are tried. When the default can take the conversation,
// they go in on the default.
func TestRelayToAConversationWhoseGatewayWasDeleted(t *testing.T) {
	r := newRelayRig(t, "claude", "key", "codex", nil, nil) // the default is another agent's
	for _, text := range []string{"first words", "second words"} {
		if res := r.relay(t, text); res.IsError {
			t.Fatalf("conversation_send: %+v", res)
		}
	}
	r.idle(t)
	r.settle(t, "both are told", func() bool {
		toSender, told := r.hub.sentTo("main-chat")
		return told == 1 && len(toSender) == 1
	})
	if toSender, _ := r.hub.sentTo("main-chat"); !strings.Contains(toSender[0].Text, "has not been delivered yet") || !strings.Contains(toSender[0].Text, "launcher_missing") {
		t.Fatalf("the sender is told %q", toSender[0].Text)
	}
	r.settle(t, "both messages are tried again", func() bool {
		r.idle(t)
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.tries >= 6
	})
	sent, told := r.hub.sentTo("active")
	if toSender, _ := r.hub.sentTo("main-chat"); len(sent) != 0 || told != 1 || len(toSender) != 1 {
		t.Fatalf("after more tries: chat was sent %+v, its sender told %d times, the owner %d", sent, len(toSender), told)
	}

	r.setDefault(t, "claude", 2)
	r.ProfileChanged(t.Context())
	r.settle(t, "the messages go in", func() bool {
		r.idle(t)
		sent, _ := r.hub.sentTo("active")
		return len(sent) == 2
	})
	sent, _ = r.hub.sentTo("active")
	if slices.ContainsFunc(sent, func(s sentRelay) bool { return s.Launcher != "claude" }) || !strings.Contains(sent[0].Text, "first words") || !strings.Contains(sent[1].Text, "second words") {
		t.Fatalf("sent %+v, want both on claude in order", sent)
	}
}
