package integration_test

import (
	"context"
	"encoding/json"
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

// A conversation was switched to a gateway that was deleted while the default could not take the conversation. A message
// from another conversation waits there: the owner and the sender are told, once each, however many messages wait and
// however often they are tried. When the default can take it, they go in on the default.
func TestRelayToAConversationWhoseGatewayWasDeleted(t *testing.T) {
	ctx := t.Context()
	st, _, _ := pooltest.OpenObserved(t, pooltest.Migrated(t, db.ManagerSet, true))
	must(t, st.PutSetting(ctx, settings.ProfileKey, map[string]any{"machine_id": "server", "main": "main-chat", "main_machine_id": "server", "leaders": []string{"chat"}}))
	def := func(launcher string, revision int64) {
		must(t, st.PutSetting(ctx, models.ModelRecordKey("assistant"), models.ModelRecord{Revision: revision, Binding: assistantwire.ModelBinding{Provider: "launcher." + launcher}}))
	}
	def("codex", 1) // another agent's
	must(t, st.PutSetting(ctx, models.LaunchersManagedKey, []models.StoredLauncher{}))
	must(t, st.PutSetting(ctx, "launchers.removed", []map[string]any{{"name": "gw", "at": time.Now(), "profile": "key"}}))
	must(t, st.AdoptConversation(ctx, "server", "chat", "first", "claude", "h-one"))
	must(t, st.BeginConversationSwitch(ctx, "server", "chat", db.ConversationSwitch{OperationID: "op", ExpectedEpoch: 1, SourceSegment: "first", Request: json.RawMessage(`{}`)}))
	must(t, st.PrepareConversationSegment(ctx, "server", "chat", "op", logwire.Segment{ID: "second", MachineID: "server", SessionID: "active", Engine: "claude", SourceHistory: "h-two", Launcher: "gw"}, db.SegmentRoute{}, 0))
	must(t, st.ActivateConversationSegment(ctx, "server", "chat", "op", 1))
	must(t, st.ResolveConversationSwitch(ctx, "server", "chat", "op", "accepted", ""))

	hub := &relaySendHub{handoffTestHub: newHandoffTestHub()}
	row := func(id, status string) proto.Session {
		return proto.Session{MachineID: "server", SessionID: id, Cwd: "/home/user/.persona/assistant", Assistant: true, Agent: "claude", Launcher: "claude", Status: status, Rev: 1}
	}
	rows := func(chat string) []proto.Session {
		return []proto.Session{row("main-chat", proto.StatusIdle), row("chat", chat), row("active", chat)}
	}
	for _, r := range rows(proto.StatusWorking) {
		hub.sessions[[2]string{"server", r.SessionID}] = r
	}
	devs := &lookupTestDevices{Devices: devices.New(devices.Options{}), rows: map[string][]proto.Session{"server": rows(proto.StatusWorking)}}
	var clock struct {
		sync.Mutex
		ahead time.Duration
	}
	svc := assistant.New(assistant.Options{Hub: hub, Devices: relaySendDevices{devs, hub}, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: func(string, ...any) {},
		RelayNow: func() time.Time { clock.Lock(); defer clock.Unlock(); return time.Now().Add(clock.ahead) }})
	settle := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				sent, told := hub.sentTo("active")
				toSender, _ := hub.sentTo("main-chat")
				t.Fatalf("%s: chat was sent %+v, its sender %+v, the owner told %d times", what, sent, toSender, told)
			}
		}
	}
	idle := func() {
		clock.Lock()
		clock.ahead += 2 * time.Hour // past any gap between two tries
		clock.Unlock()
		devs.mu.Lock()
		devs.rows["server"] = rows(proto.StatusIdle)
		devs.mu.Unlock()
		for _, r := range rows(proto.StatusIdle) {
			hub.handoffTestHub.mu.Lock()
			hub.sessions[[2]string{"server", r.SessionID}] = r
			hub.handoffTestHub.mu.Unlock()
		}
		svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: rows(proto.StatusIdle)})
	}
	for _, text := range []string{"first words", "second words"} {
		raw, _ := json.Marshal(map[string]any{"id": "chat", "text": text})
		if res := svc.Tool(ctx, assistant.ToolCall{MachineID: "server", SessionID: "main-chat", Name: "conversation_send", Arguments: raw}); res.IsError {
			t.Fatalf("conversation_send: %+v", res)
		}
	}

	idle()
	settle("both are told", func() bool {
		toSender, told := hub.sentTo("main-chat")
		return told == 1 && len(toSender) == 1
	})
	if toSender, _ := hub.sentTo("main-chat"); !strings.Contains(toSender[0].Text, "has not been delivered yet") || !strings.Contains(toSender[0].Text, "launcher_missing") {
		t.Fatalf("the sender is told %q", toSender[0].Text)
	}
	for range 3 {
		idle()
		time.Sleep(100 * time.Millisecond)
	}
	sent, told := hub.sentTo("active")
	if toSender, _ := hub.sentTo("main-chat"); len(sent) != 0 || told != 1 || len(toSender) != 1 {
		t.Fatalf("after more tries: chat was sent %+v, its sender told %d times, the owner %d", sent, len(toSender), told)
	}

	def("claude", 2)
	svc.ProfileChanged(ctx)
	settle("the messages go in", func() bool {
		idle()
		sent, _ := hub.sentTo("active")
		return len(sent) == 2
	})
	sent, _ = hub.sentTo("active")
	if slices.ContainsFunc(sent, func(s sentRelay) bool { return s.Launcher != "claude" }) || !strings.Contains(sent[0].Text, "first words") || !strings.Contains(sent[1].Text, "second words") {
		t.Fatalf("sent %+v, want both on claude in order", sent)
	}
}
