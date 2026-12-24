package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// movedChat is a desktop chat Persona did not start that switched computers: its address stays origin-mac/chat-switched,
// and it runs in phys-target on target-box.
type movedChat struct {
	s    *assistant.Service
	hub  *movedChatHub
	conn *pgx.Conn
}

// movedChatHub records which computer and session each message goes to, and hands out the owner's cards.
type movedChatHub struct {
	*logicalRRHub
	allShownOnline bool // devices.list as the real hub can answer: a computer is shown online through chats that moved away from it
	cards          chan proto.Interaction
	sentMu         sync.Mutex
	sent           []string
	asked          []string
}

func (h *movedChatHub) Tell(event string, params any) error {
	if fi, ok := params.(assistantwire.FleetInteraction); ok && event == assistantwire.EventFleetInteraction && fi.Interaction.OwnerProposal {
		h.sentMu.Lock()
		first := !slices.Contains(h.asked, fi.Interaction.ID)
		if first {
			h.asked = append(h.asked, fi.Interaction.ID)
		}
		h.sentMu.Unlock()
		if first {
			h.cards <- fi.Interaction
		}
	}
	return h.logicalRRHub.Tell(event, params)
}

func (h *movedChatHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceDevicesList && h.allShownOnline {
		list, _ := h.Devices(ctx)
		for i := range list {
			list[i].Online, list[i].Reachable = true, true
		}
		return json.Marshal(map[string]any{"devices": list})
	}
	out, err := h.logicalRRHub.DeviceCall(ctx, p)
	if err == nil && (p.Method == assistantwire.DeviceSessionSend || p.Method == assistantwire.DeviceSessionSendOnce) {
		var to struct {
			SessionID string `json:"session_id"`
		}
		raw, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(raw, &to)
		h.sentMu.Lock()
		h.sent = append(h.sent, p.Device+"/"+to.SessionID)
		h.sentMu.Unlock()
	}
	return out, err
}

// counts are the messages that reached a computer and the cards the owner was shown.
func (h *movedChatHub) counts() (sent []string, cards int) {
	h.sentMu.Lock()
	defer h.sentMu.Unlock()
	return slices.Clone(h.sent), len(h.asked)
}

// movedChatDevices keeps the last list of a computer that went away, as the devices layer does.
type movedChatDevices struct {
	*logicalRRDevices
	hub *movedChatHub
}

func (d *movedChatDevices) Sessions(id string) ([]proto.Session, bool) {
	if !d.Has(id) {
		return nil, false
	}
	d.hub.resumeFakeHub.mu.Lock()
	defer d.hub.resumeFakeHub.mu.Unlock()
	return slices.Clone(d.hub.resumeFakeHub.sessions[id]), true
}

func (d *movedChatDevices) Session(id, sid string) (proto.Session, bool) {
	list, _ := d.Sessions(id)
	if i := slices.IndexFunc(list, func(c proto.Session) bool { return c.SessionID == sid }); i >= 0 {
		return list[i], true
	}
	return proto.Session{}, false
}

func (d *movedChatDevices) CallNode(ctx context.Context, id, method string, raw json.RawMessage) (json.RawMessage, error) {
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: id, Method: method, Params: raw})
}

func (d *movedChatDevices) Call(ctx context.Context, id, method string, params any) (json.RawMessage, error) {
	raw, _ := json.Marshal(params)
	return d.CallNode(ctx, id, method, raw)
}

func newMovedChat(t *testing.T) *movedChat {
	t.Helper()
	database, dsn := openIsolatedManagerDBWithURL(t)
	if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001"}); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	m := &movedChat{conn: conn}
	m.exec(t, `INSERT INTO logical_conversations(machine_id, session_id, history, epoch, revision) VALUES('origin-mac', 'chat-switched', 'hist-1', 2, 42)`)
	m.exec(t, `INSERT INTO conversation_segments(id, logical_machine, logical_session, ordinal, machine_id, session_id, engine, source_history, seq_offset, state)
		VALUES('seg-1', 'origin-mac', 'chat-switched', 1, 'origin-mac', 'chat-switched', 'codex', 'hist-1', 0, 'retired'),
		      ('seg-2', 'origin-mac', 'chat-switched', 2, 'target-box', 'phys-target', 'codex', 'hist-2', 10, 'active')`)

	m.hub = &movedChatHub{logicalRRHub: &logicalRRHub{rrHub: newRRHub(t, `{"verdict":"done","reason":"ok"}`)}, cards: make(chan proto.Interaction, 4)}
	for _, id := range []string{"server", "origin-mac", "target-box"} {
		m.hub.setConnectedAt(id, time.Now().Add(-time.Hour))
	}
	m.hub.setSessions("server", movedChatMain())
	m.hub.setSessions("target-box", movedChatRow("target-box", "phys-target", "thread-1"))
	m.s = assistant.New(assistant.Options{
		Hub:   m.hub,
		Store: func() assistant.Store { return database },
		Devices: &movedChatDevices{hub: m.hub, logicalRRDevices: &logicalRRDevices{rrDevices: &rrDevices{rr: m.hub.rrHub,
			settleIntegrationDevices: &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: m.hub.settleIntegrationHub}}}},
		Logf: safeTestLogf(t),
	})
	t.Cleanup(m.s.Close)
	return m
}

func movedChatMain() proto.Session {
	return proto.Session{SessionID: "main0001", MachineID: "server", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant"}
}

func movedChatRow(machine, session, thread string) proto.Session {
	return proto.Session{
		SessionID: session, MachineID: machine, Agent: "codex", SourceKind: "codex_app_server", SourceThreadID: thread,
		Title: "Sample notes", Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app",
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: time.Now().UTC(), Rev: 10,
	}
}

func (m *movedChat) exec(t *testing.T, query string) {
	t.Helper()
	if _, err := m.conn.Exec(t.Context(), query); err != nil {
		t.Fatal(err)
	}
}

// away takes a computer offline. Its last list stays, and its rows' status is no longer known.
func (m *movedChat) away(machine string) {
	m.hub.setMachineErr(machine, errors.New("node "+machine+" disconnected"))
	m.hub.resumeFakeHub.mu.Lock()
	defer m.hub.resumeFakeHub.mu.Unlock()
	for i := range m.hub.resumeFakeHub.sessions[machine] {
		m.hub.resumeFakeHub.sessions[machine][i].Status = proto.StatusUnknown
	}
}

// send hands the chat a new task by its address, as the main conversation does.
func (m *movedChat) send(ctx context.Context) chan proto.ToolResult {
	done := make(chan proto.ToolResult, 1)
	raw := json.RawMessage(`{"machine":"origin-mac","session_id":"chat-switched","text":"Read the checklist.","task":{"title":"Sample review","done_when":["the gaps are listed"]}}`)
	go func() {
		done <- m.s.Tool(ctx, assistant.ToolCall{MachineID: "server", SessionID: "main0001", Name: "agent_send", Arguments: raw})
	}()
	return done
}

// card waits for the owner's card about the new task. Nothing may have been sent or made by then.
func (m *movedChat) card(t *testing.T, done chan proto.ToolResult) proto.Interaction {
	t.Helper()
	select {
	case card := <-m.hub.cards:
		if sent, _ := m.hub.counts(); len(sent) != 0 || len(m.s.ActiveTasks(t.Context())) != 0 {
			t.Fatalf("before the owner's answer: sent=%v tasks=%v", sent, m.s.ActiveTasks(t.Context()))
		}
		if card.ToolName != "agent_send" || !strings.Contains(card.Summary, "Sample notes") || !strings.Contains(card.Summary, "Read the checklist.") {
			t.Fatalf("card = %+v", card)
		}
		return card
	case got := <-done:
		t.Fatalf("no card was shown: %+v", got)
	case <-time.After(20 * time.Second):
		t.Fatal("no card and no answer")
	}
	return proto.Interaction{}
}

func (m *movedChat) approve(t *testing.T, card proto.Interaction) {
	t.Helper()
	if _, err := m.s.Action(t.Context(), assistant.Action{Op: "answer", InteractionID: card.ID, Answer: json.RawMessage(`{"allow":true}`)}); err != nil {
		t.Fatal(err)
	}
}

func (m *movedChat) wantSent(t *testing.T, got proto.ToolResult) {
	t.Helper()
	sent, cards := m.hub.counts()
	if tasks := m.s.ActiveTasks(t.Context()); got.IsError || !slices.Equal(sent, []string{"target-box/phys-target"}) || cards != 1 || len(tasks) != 1 {
		t.Fatalf("sent=%v cards=%d tasks=%d result=%+v", sent, cards, len(tasks), got)
	}
}

func (m *movedChat) wantRefused(t *testing.T, got proto.ToolResult, wantCards int) {
	t.Helper()
	sent, cards := m.hub.counts()
	if tasks := m.s.ActiveTasks(t.Context()); !got.IsError || !strings.Contains(got.Content[0].Text, "the task recipient changed") ||
		len(sent) != 0 || cards != wantCards || len(tasks) != 0 {
		t.Fatalf("want a refusal after %d cards: sent=%v cards=%d tasks=%d result=%+v", wantCards, sent, cards, len(tasks), got)
	}
}

// What has to be up for a new task is the computer the chat runs on. Its first computer only names it.
func TestNewTaskForAMovedDesktopChatNeedsTheComputerItRunsOn(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		firstAway, onAway, shown bool
	}{
		{name: "both online"},
		{name: "first computer offline", firstAway: true},
		{name: "current computer offline", onAway: true},
		{name: "both offline", firstAway: true, onAway: true},
		{name: "first computer offline but shown online", firstAway: true, shown: true},
		{name: "current computer offline but shown online", onAway: true, shown: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newMovedChat(t)
			m.hub.allShownOnline = tc.shown
			if tc.firstAway {
				m.away("origin-mac")
			}
			if tc.onAway {
				m.away("target-box")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			done := m.send(ctx)
			if tc.onAway {
				select {
				case got := <-done:
					m.wantRefused(t, got, 0)
				case card := <-m.hub.cards:
					t.Fatalf("the owner was asked about a chat that cannot be reached: %q", card.Summary)
				}
				return
			}
			m.approve(t, m.card(t, done))
			m.wantSent(t, <-done)
		})
	}
}

// The chat is looked at again once the owner answered: only the one the card was about gets the task, where it runs now.
func TestNewTaskForAMovedDesktopChatIsCheckedAgainAfterTheCard(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *movedChat)
		sent   bool
	}{
		{name: "nothing changed", change: func(*testing.T, *movedChat) {}, sent: true},
		{name: "first computer came back", change: func(_ *testing.T, m *movedChat) { m.hub.setMachineErr("origin-mac", nil) }, sent: true},
		{name: "current computer went offline", change: func(_ *testing.T, m *movedChat) { m.away("target-box") }},
		{name: "switched computers again", change: func(t *testing.T, m *movedChat) {
			m.hub.setSessions("server", movedChatMain(), movedChatRow("server", "phys-second", "thread-2"))
			m.exec(t, `UPDATE conversation_segments SET state = 'retired' WHERE id = 'seg-2'`)
			m.exec(t, `INSERT INTO conversation_segments(id, logical_machine, logical_session, ordinal, machine_id, session_id, engine, source_history, seq_offset, state)
				VALUES('seg-3', 'origin-mac', 'chat-switched', 3, 'server', 'phys-second', 'codex', 'hist-3', 20, 'active')`)
			m.exec(t, `UPDATE logical_conversations SET epoch = 3, revision = 43 WHERE session_id = 'chat-switched'`)
			waitSettleUntil(t, "the service to see the second switch", 10*time.Second, func() bool {
				row, ok := m.s.Session(t.Context(), "origin-mac", "chat-switched")
				return ok && row.ExecutionMachineID() == "server"
			})
		}},
		{name: "archived", change: func(_ *testing.T, m *movedChat) {
			row := movedChatRow("target-box", "phys-target", "thread-1")
			row.Archived = true
			m.hub.setSessions("target-box", row)
		}},
		{name: "another thread", change: func(_ *testing.T, m *movedChat) {
			m.hub.setSessions("target-box", movedChatRow("target-box", "phys-target", "thread-9"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newMovedChat(t)
			m.away("origin-mac")
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			done := m.send(ctx)
			card := m.card(t, done)
			tc.change(t, m)
			m.approve(t, card)
			if got := <-done; tc.sent {
				m.wantSent(t, got)
			} else {
				m.wantRefused(t, got, 1)
			}
		})
	}
}
