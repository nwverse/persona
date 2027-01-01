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
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type interruptTestHub struct {
	mu           sync.Mutex
	devices      []assistant.Device
	sessions     map[string][]proto.Session
	cards        chan proto.Interaction
	seenCard     map[string]bool
	interrupts   []string
	sends        []string
	interruptRes map[string]any
}

func newInterruptTestHub() *interruptTestHub {
	return &interruptTestHub{
		devices: []assistant.Device{
			{ID: "server", Name: "Server", Online: true, Reachable: true},
			{ID: "box", Name: "Box", Online: true, Reachable: true},
		},
		sessions: map[string][]proto.Session{
			"server": {{
				MachineID: "server", SessionID: "health-conv", Assistant: true,
				Space: assistant.SpaceHealth, Status: proto.StatusIdle,
			}},
		},
		cards:        make(chan proto.Interaction, 16),
		seenCard:     map[string]bool{},
		interruptRes: map[string]any{"ok": true, "settled": true},
	}
}

func (*interruptTestHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Owner: "owner", Locale: "en", Assistant: assistant.Placement{MachineID: "server"}}, nil
}

func (h *interruptTestHub) DeviceCall(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch call.Method {
	case assistant.DeviceDevicesList:
		return json.Marshal(map[string]any{"devices": h.devices, "complete": true})
	case assistant.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": h.sessions[call.Device]})
	case assistant.DeviceSessionGet:
		var args struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &args)
		for _, s := range h.sessions[call.Device] {
			if s.SessionID == args.SessionID {
				return json.Marshal(map[string]any{"session": s, "ok": true})
			}
		}
		return json.RawMessage(`{"ok":false}`), nil
	case "session.interrupt", assistant.DeviceSessionSend:
		var args struct {
			SessionID string `json:"session_id"`
			Text      string `json:"text"`
		}
		if err := json.Unmarshal(call.Params, &args); err != nil {
			return nil, err
		}
		target := call.Device + "/" + args.SessionID
		if call.Method == "session.interrupt" {
			h.interrupts = append(h.interrupts, target)
			return json.Marshal(h.interruptRes)
		}
		h.sends = append(h.sends, target+":"+args.Text)
		return json.Marshal(map[string]any{"ok": true})
	default:
		return json.RawMessage(`{}`), nil
	}
}

func (*interruptTestHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*interruptTestHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (*interruptTestHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (*interruptTestHub) Broadcast(context.Context, assistant.Broadcast)           {}
func (*interruptTestHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}

func (h *interruptTestHub) recordCard(ix proto.Interaction) {
	if ix.ID == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.seenCard[ix.ID] {
		return
	}
	h.seenCard[ix.ID] = true
	h.cards <- ix
}

func (h *interruptTestHub) Tell(event string, payload any) error {
	if event == assistantwire.EventFleetInteraction {
		if fi, ok := payload.(assistantwire.FleetInteraction); ok {
			h.recordCard(fi.Interaction)
		}
	}
	return nil
}

func (h *interruptTestHub) Snapshot(_ context.Context, snap assistant.Snapshot) (assistant.SnapshotResult, error) {
	for _, ix := range snap.Interactions {
		h.recordCard(ix)
	}
	return assistant.SnapshotResult{}, nil
}

func (h *interruptTestHub) setTarget(sessions ...proto.Session) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sessions["box"] = sessions
}

func toolResultText(res proto.ToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		b.WriteString(c.Text)
	}
	return b.String()
}

// runInterruptWithPhoneWait starts agent_interrupt from a health-space conversation (so a phone confirmation card
// opens), invokes whileWaiting once the card is live, approves the card, and returns the tool result and text.
func runInterruptWithPhoneWait(t *testing.T, svc *assistant.Service, h *interruptTestHub, args map[string]any, whileWaiting func()) (proto.ToolResult, string) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- svc.Tool(t.Context(), assistant.ToolCall{
			MachineID: "server", SessionID: "health-conv", Name: "agent_interrupt", Arguments: raw,
		})
	}()
	var card proto.Interaction
	select {
	case card = <-h.cards:
	case res := <-done:
		t.Fatalf("agent_interrupt returned before phone confirmation card: isError=%v text=%q", res.IsError, toolResultText(res))
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for phone confirmation card")
	}
	if whileWaiting != nil {
		whileWaiting()
	}
	if _, err := svc.Action(t.Context(), assistant.Action{
		Op: "answer", InteractionID: card.ID, Answer: json.RawMessage(`{"allow":true}`),
	}); err != nil {
		t.Fatalf("answer card: %v", err)
	}
	select {
	case res := <-done:
		return res, toolResultText(res)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for agent_interrupt result")
		return proto.ToolResult{}, ""
	}
}

func TestAgentInterruptRechecksStatusAfterPhoneConfirmation(t *testing.T) {
	working := proto.Session{
		MachineID: "box", SessionID: "s1abcdef", Cwd: "/code/app", Agent: "claude",
		Space: assistant.SpaceHealth, Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: time.Now(),
	}

	idle, background, offline, unknown := working, working, working, working
	idle.Status, idle.State = proto.StatusIdle, proto.StateIdle
	background.Status, background.Background = proto.StatusIdle, []proto.BackgroundTask{{ID: "b1"}}
	offline.Status, offline.State = proto.StatusOffline, proto.StateIdle
	unknown.Status = proto.StatusUnknown
	const target = "box/s1abcdef"
	redirect := target + ":" + prompts.MessageSourceText("continue", prompts.SentSource("health-conv", "continue"))
	for _, tc := range []struct {
		name                string
		after               *proto.Session
		then                string
		notRunning, refused bool
		stops, sends        []string
	}{
		{name: "turn finishes", after: &idle},
		{name: "turn finishes with background work", after: &background},
		{name: "stopped", after: &offline, then: "keep going", refused: true},
		{name: "disappeared", then: "keep going", refused: true},
		{name: "unknown status", after: &unknown, stops: []string{target}},
		{name: "node reports no turn", after: &working, notRunning: true, stops: []string{target}},
		{name: "node reports no turn, redirect", after: &working, notRunning: true, then: "continue", stops: []string{target}, sends: []string{redirect}},
		{name: "turn finishes, redirect", after: &idle, then: "continue", sends: []string{redirect}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newInterruptTestHub()
			h.setTarget(working)
			if tc.notRunning {
				h.interruptRes["not_running"] = true
			}
			svc := assistant.New(assistant.Options{Hub: h, Logf: t.Logf})
			args := map[string]any{"machine": "box", "session_id": working.SessionID}
			if tc.then != "" {
				args["then"] = tc.then
			}
			res, text := runInterruptWithPhoneWait(t, svc, h, args, func() {
				h.mu.Lock()
				defer h.mu.Unlock()
				if len(h.interrupts)+len(h.sends) != 0 {
					t.Errorf("acted before approval: stops=%v sends=%v", h.interrupts, h.sends)
				}
				h.sessions["box"] = nil
				if tc.after != nil {
					h.sessions["box"] = []proto.Session{*tc.after}
				}
			})
			h.mu.Lock()
			defer h.mu.Unlock()
			if res.IsError != tc.refused || !slices.Equal(h.interrupts, tc.stops) || !slices.Equal(h.sends, tc.sends) {
				t.Fatalf("error=%v (%q), stops=%v sends=%v, want %v %v %v", res.IsError, text, h.interrupts, h.sends, tc.refused, tc.stops, tc.sends)
			}
		})
	}
}
