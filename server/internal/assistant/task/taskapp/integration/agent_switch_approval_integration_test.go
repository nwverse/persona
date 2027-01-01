package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/agentswitch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// switchIntegHub records the launcher-switch node calls and makes session.screen fail, as the root switchRig's
// disableScreenProbe does, so a blocked terminal with no dialog does not grow a synthetic screen card.
type switchIntegHub struct {
	*resumeFakeHub

	mu          sync.Mutex
	switchCalls []switchIntegCall
	listed      []proto.Interaction
	toldCh      chan string
	protected   map[string]bool
	protectedMu sync.Mutex
	registered  []proto.Interaction
}

type switchIntegCall struct {
	method string
	params map[string]any
}

func newSwitchIntegHub() *switchIntegHub {
	return &switchIntegHub{
		resumeFakeHub: newResumeFakeHub(),
		toldCh:        make(chan string, 64),
		protected:     map[string]bool{},
	}
}

func (h *switchIntegHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case "session.screen":
		return nil, errors.New("no screen")
	case assistantwire.DeviceSessionModes, assistantwire.DeviceSessionSend, assistantwire.DeviceSessionSwitch:
		var params map[string]any
		_ = json.Unmarshal(p.Params, &params)
		h.mu.Lock()
		h.switchCalls = append(h.switchCalls, switchIntegCall{method: p.Method, params: params})
		h.mu.Unlock()
	case assistantwire.DeviceInteractionsList:
		h.mu.Lock()
		listed := append([]proto.Interaction(nil), h.listed...)
		h.mu.Unlock()
		raw, _ := json.Marshal(map[string]any{"interactions": listed})
		return raw, nil
	}
	return h.resumeFakeHub.DeviceCall(ctx, p)
}

func (h *switchIntegHub) Tell(event string, params any) error {
	if event == assistantwire.EventFleetInteraction {
		if fi, ok := params.(assistantwire.FleetInteraction); ok {
			select {
			case h.toldCh <- fi.Interaction.ID:
			default:
			}
		}
	}
	return h.resumeFakeHub.Tell(event, params)
}

func (h *switchIntegHub) calls() []switchIntegCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]switchIntegCall(nil), h.switchCalls...)
}

func (h *switchIntegHub) listedSnapshot() []proto.Interaction {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]proto.Interaction(nil), h.listed...)
}

func (h *switchIntegHub) setListed(ixs []proto.Interaction) {
	h.mu.Lock()
	h.listed = append([]proto.Interaction(nil), ixs...)
	h.mu.Unlock()
}

// switchIntegDevices routes node calls to the hub and announces both launcher-switch capabilities, like the root
// switchRig's fleet devices and gatedDevices in round_close_test.go.
type switchIntegDevices struct {
	*devices.Devices
	hub *switchIntegHub
}

func (d *switchIntegDevices) Has(id string) bool         { return id == "server" || id == "box" }
func (d *switchIntegDevices) Canonical(id string) string { return id }
func (d *switchIntegDevices) NodeAnnounced(string, string) bool {
	return true
}
func (d *switchIntegDevices) List() []devices.Summary {
	return []devices.Summary{
		{ID: "server", Name: "Server", Online: true, Reachable: true},
		{ID: "box", Name: "Box", Online: true, Reachable: true},
	}
}
func (d *switchIntegDevices) Summary(id string) (devices.Summary, bool) {
	return devices.Summary{ID: id, Name: id, Online: true, Reachable: true}, d.Has(id)
}
func (d *switchIntegDevices) Sessions(id string) ([]proto.Session, bool) {
	d.hub.resumeFakeHub.mu.Lock()
	defer d.hub.resumeFakeHub.mu.Unlock()
	rows, ok := d.hub.resumeFakeHub.sessions[id]
	return append([]proto.Session(nil), rows...), ok
}
func (d *switchIntegDevices) Session(id, sid string) (proto.Session, bool) {
	sessions, _ := d.Sessions(id)
	for _, c := range sessions {
		if c.SessionID == sid {
			return c, true
		}
	}
	return proto.Session{}, false
}
func (d *switchIntegDevices) CurrentConnectionListed(id string) bool { return d.Has(id) }
func (d *switchIntegDevices) Shown(id string) (devices.Shown, bool) {
	return devices.Shown{Listed: d.Has(id)}, d.Has(id)
}
func (d *switchIntegDevices) CallNode(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, error) {
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: machine, Method: method, Params: raw})
}

type switchIntegEnv struct {
	t      *testing.T
	ctx    context.Context
	cancel context.CancelFunc
	svc    *assistant.Service
	hub    *switchIntegHub
	store  *resumeFakeStore
}

func newSwitchIntegEnv(t *testing.T) *switchIntegEnv {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	hub := newSwitchIntegHub()
	store := newResumeFakeStore()
	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":    "server",
		"main":          "conv1",
		"leaders":       []string{"conv1"},
		"done_delay_ms": 1,
	}); err != nil {
		t.Fatal(err)
	}
	devs := &switchIntegDevices{Devices: devices.New(devices.Options{}), hub: hub}
	svc := newService(assistant.Options{
		Hub:     hub,
		Devices: devs,
		Store:   func() assistant.Store { return store },
		Logf:    safeTestLogf(t),
	})
	t.Cleanup(func() {
		cancel()
		svc.Close()
	})
	hub.setSessions("server", proto.Session{
		SessionID: "conv1", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
	})
	svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: []proto.Session{{
		SessionID: "conv1", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
	}}})
	e := &switchIntegEnv{t: t, ctx: ctx, cancel: cancel, svc: svc, hub: hub, store: store}
	go e.answerUnprotectedCards()
	return e
}

// answerUnprotectedCards lets the outbound gate's own confirmation card through, as the root switchRig's default
// privacy policy did. Cards the test registers (the real approval/question) stay pending.
func (e *switchIntegEnv) answerUnprotectedCards() {
	for {
		select {
		case <-e.ctx.Done():
			return
		case ix, ok := <-e.hub.ixCh:
			if !ok {
				return
			}
			e.hub.protectedMu.Lock()
			protected := e.hub.protected[ix.ID]
			e.hub.protectedMu.Unlock()
			if protected {
				continue
			}
			allow := true
			raw, _ := json.Marshal(proto.Resolution{Allow: &allow})
			_, _ = e.svc.Action(e.ctx, assistant.Action{Op: "answer", InteractionID: ix.ID, Answer: raw})
		}
	}
}

func (e *switchIntegEnv) setBoxSession(c proto.Session) {
	c.MachineID = "box"
	e.hub.setSessions("box", c)
	e.svc.SessionsChanged(e.ctx, assistant.DeviceSessions{MachineID: "box", Sessions: []proto.Session{c}})
}

// registerCard raises ix through the product's own AskCard seam (the root pendCard helper's equivalent) and waits for
// its fleet announcement.
func (e *switchIntegEnv) registerCard(ix proto.Interaction) {
	e.hub.protectedMu.Lock()
	e.hub.protected[ix.ID] = true
	e.hub.protectedMu.Unlock()
	e.hub.registered = append(e.hub.registered, ix)
	e.hub.setListed(append(e.hub.listedSnapshot(), ix))
	go func() { _, _ = e.svc.AskCard(e.ctx, ix) }()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case id := <-e.hub.toldCh:
			if id == ix.ID {
				e.svc.InteractionRaised(e.ctx, assistant.InteractionRaised{Interaction: ix})
				e.svc.InteractionAnnounced(e.ctx, assistant.InteractionAnnounced{Interaction: ix})
				return
			}
		case <-deadline.C:
			e.t.Fatalf("card %s was not announced", ix.ID)
		}
	}
}

func (e *switchIntegEnv) pendingCount() int { return len(e.hub.registered) }

func (e *switchIntegEnv) switchCalls() []switchIntegCall { return e.hub.calls() }

func switchIntegCallsFor(calls []switchIntegCall, session string) []string {
	var out []string
	for _, c := range calls {
		if c.params["session_id"] == session {
			out = append(out, c.method)
		}
	}
	return out
}

func switchIntegQueuedLauncher(t *testing.T, store *resumeFakeStore, session string) string {
	t.Helper()
	var items map[string]agentswitch.QueuedSwitchForTest
	ok, err := store.Setting(context.Background(), agentswitch.SwitchQueueKeyForTest, &items)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		return ""
	}
	for _, w := range items {
		if w.Session == session {
			return w.Launcher
		}
	}
	return ""
}

// A terminal sitting at an ordinary dialog reports StatusBlocked without a pending card; that must not be treated as
// an unresolved approval, so the launcher switch still proceeds. A real pending interaction still blocks it.
func TestAgentSwitchOrdinaryDialogIsNotAnApproval(t *testing.T) {
	t.Run("blocked status without a card switches", func(t *testing.T) {
		e := newSwitchIntegEnv(t)
		e.setBoxSession(proto.Session{
			SessionID: "s1abcdef01", MachineID: "box", Cwd: "/code/app", Agent: "claude", Launcher: "sub",
			Status: proto.StatusBlocked, State: proto.StateIdle, UpdatedAt: time.Now(),
		})
		res, err := runToolJSON(t, e.svc, "conv1", "agent_switch", map[string]any{
			"machine": "box", "session_id": "s1abcdef", "launcher": "work", "text": "go on",
		})
		if err != nil && strings.Contains(err.Error(), "unresolved approval") {
			t.Fatalf("ordinary dialog blocked the switch: %v", err)
		}
		if len(e.switchCalls()) == 0 {
			t.Fatalf("switch did not reach the node: res=%q err=%v calls=%+v", res, err, e.switchCalls())
		}
	})

	t.Run("a real pending card still blocks", func(t *testing.T) {
		e := newSwitchIntegEnv(t)
		e.setBoxSession(proto.Session{
			SessionID: "s1abcdef01", MachineID: "box", Cwd: "/code/app", Agent: "claude", Launcher: "sub",
			Status: proto.StatusBlocked, State: proto.StateNeedsYou, UpdatedAt: time.Now(),
		})
		e.registerCard(proto.Interaction{
			ID: "ix_wait", MachineID: "box", SessionID: "s1abcdef01", Kind: proto.IxPermission,
			ToolName: "Bash", CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Hour),
		})
		_, err := runToolJSON(t, e.svc, "conv1", "agent_switch", map[string]any{
			"machine": "box", "session_id": "s1abcdef", "launcher": "work", "text": "go on",
		})
		if err == nil || !strings.Contains(err.Error(), "unresolved approval") {
			t.Fatalf("real card did not block the switch: %v", err)
		}
		if calls := e.switchCalls(); len(calls) != 0 {
			t.Fatalf("switch reached the node while a card was pending: %+v", calls)
		}
	})
}

// switchIntegLimitScreen is a screen fixture of Claude Code's usage limit.
