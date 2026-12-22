package integration_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// noVisitorIsolationNode announces StartSessionID (so #34993's session-ID gate passes)
// but omits VisitorIsolation, modeling an older node build that does not understand the visitor mark.
type noVisitorIsolationNode struct {
	*fleetTestDevices
	old string
}

func (d noVisitorIsolationNode) NodeAnnounced(machine, capability string) bool {
	if capability == nodeproto.StartSessionID {
		return true
	}
	return capability == nodeproto.VisitorIsolation && machine != d.old
}

// Hub/assistant vouches "visitor": true on every start and send (assistant.send, session.start,
// session.send, session.send_once, SendParams, AgentStartParams resume) for a visitor-tree session,
// strips caller-supplied "visitor" on owner calls, and leaves owner starts/sends unchanged.
func TestVisitorEndorsementOnStartsAndSends(t *testing.T) {
	w := newVisitorWorld(t)
	var mu sync.Mutex
	type recordedCall struct {
		method string
		params map[string]any
	}
	var calls []recordedCall
	capture := func(method string) {
		w.hub.vmu.Lock()
		if w.hub.nodes == nil {
			w.hub.nodes = map[string]func(map[string]any) (any, error){}
		}
		w.hub.nodes[method] = func(p map[string]any) (any, error) {
			mu.Lock()
			cp := map[string]any{}
			for k, v := range p {
				cp[k] = v
			}
			calls = append(calls, recordedCall{method: method, params: cp})
			mu.Unlock()
			return map[string]any{"ok": true}, nil
		}
		w.hub.vmu.Unlock()
	}
	capture(assistant.DeviceSessionSend)
	capture(assistant.DeviceSessionSendOnce)
	capture(assistant.DeviceAssistantSend)

	full := w.on("full session", w.full, true)
	owner := w.on("owner", "owner-main", true)

	// 1. Visitor full session spawns an Agent via agent_start -> session.start carries visitor: true.
	w.hub.vmu.Lock()
	beforeStarts := len(w.hub.starts)
	w.hub.vmu.Unlock()
	visitorAgent := w.open(w.full, "agent_start")
	w.hub.vmu.Lock()
	var visitorStart map[string]any
	for _, st := range w.hub.starts[beforeStarts:] {
		if sid, _ := st["session_id"].(string); sid == visitorAgent {
			visitorStart = st
		}
	}
	w.hub.vmu.Unlock()
	if visitorStart == nil || visitorStart["visitor"] != true {
		t.Fatalf("visitor agent_start session.start did not carry visitor=true: %+v", visitorStart)
	}

	// 2. Owner spawns an Agent -> session.start does NOT carry visitor.
	w.hub.vmu.Lock()
	beforeOwnerStarts := len(w.hub.starts)
	w.hub.vmu.Unlock()
	if out, refused := owner.Call("agent_start", `{"machine":"server","cwd":"/home/u/work/elsewhere","prompt":"owner work","launcher":"claude"}`); refused {
		t.Fatalf("owner agent_start refused: %s", out)
	}
	w.hub.vmu.Lock()
	ownerStarts := append([]map[string]any(nil), w.hub.starts[beforeOwnerStarts:]...)
	w.hub.vmu.Unlock()
	if len(ownerStarts) == 0 {
		t.Fatal("expected owner session.start to reach node")
	}
	if _, has := ownerStarts[0]["visitor"]; has {
		t.Fatalf("owner session.start unexpectedly carried visitor: %+v", ownerStarts[0])
	}

	// 3. Visitor sends to its child conversation via conversation_send -> session.send carries visitor: true;
	// owner sends to visitorAgent via agent_send -> session.send ALSO carries visitor: true;
	// owner sends to its own Agent via agent_send -> session.send does NOT carry visitor.
	if out, refused := full.Call("conversation_send", `{"id":"`+w.child+`","text":"continue child"}`); refused {
		t.Fatalf("visitor conversation_send refused: %s", out)
	}
	if out, refused := owner.Call("agent_send", `{"machine":"server","session_id":"`+visitorAgent+`","text":"continue visitor agent"}`); refused {
		t.Fatalf("owner agent_send to visitorAgent refused: %s", out)
	}
	if out, refused := owner.Call("agent_send", `{"machine":"server","session_id":"agent-1","text":"owner continue"}`); refused {
		t.Fatalf("owner agent_send refused: %s", out)
	}
	mu.Lock()
	var sawVisitorChildSend, sawVisitorAgentSend, sawOwnerAgentSend bool
	for _, c := range calls {
		if c.method != assistant.DeviceSessionSend && c.method != assistant.DeviceSessionSendOnce && c.method != assistant.DeviceAssistantSend {
			continue
		}
		sid, _ := c.params["session_id"].(string)
		if sid == w.child {
			sawVisitorChildSend = true
			if c.params["visitor"] != true {
				t.Errorf("visitor %s to child %s missing visitor=true: %+v", c.method, sid, c.params)
			}
		}
		if sid == visitorAgent {
			sawVisitorAgentSend = true
			if c.params["visitor"] != true {
				t.Errorf("visitor %s to %s missing visitor=true: %+v", c.method, sid, c.params)
			}
		}
		if sid == "agent-1" {
			sawOwnerAgentSend = true
			if _, has := c.params["visitor"]; has {
				t.Errorf("owner %s to %s unexpectedly carried visitor: %+v", c.method, sid, c.params)
			}
		}
	}
	mu.Unlock()
	if !sawVisitorChildSend {
		t.Fatalf("did not observe visitor send to child %s", w.child)
	}
	if !sawVisitorAgentSend {
		t.Fatalf("did not observe visitor send to %s", visitorAgent)
	}
	if !sawOwnerAgentSend {
		t.Fatal("did not observe owner send to agent-1")
	}

	// 5. SendParams (hub app send + assistant.model) vouches visitor: true for visitor full session
	// and strips caller-supplied visitor on owner conversation.
	visSendParams, err := w.s.SendParams(context.Background(), assistant.SendParams{
		MachineID: "server", SessionID: w.full, Params: map[string]any{"text": "hi"},
	})
	if err != nil {
		t.Fatalf("SendParams(visitor): %v", err)
	}
	if visSendParams["visitor"] != true {
		t.Fatalf("SendParams(visitor) missing visitor=true: %+v", visSendParams)
	}
	ownerSendParams, err := w.s.SendParams(context.Background(), assistant.SendParams{
		MachineID: "server", SessionID: "owner-main", Params: map[string]any{"text": "hi", "visitor": true},
	})
	if err != nil {
		t.Fatalf("SendParams(owner): %v", err)
	}
	if _, has := ownerSendParams["visitor"]; has {
		t.Fatalf("SendParams(owner) did not strip caller-supplied visitor: %+v", ownerSendParams)
	}

	// 6. AgentStartParams (hub POST /api/v1/sessions resume) vouches visitor: true for visitor Agent resume
	// and strips caller-supplied visitor on owner Agent resume.
	visResume, err := w.s.AgentStartParams(context.Background(), assistant.AgentStartParams{
		MachineID: "server",
		Params:    map[string]any{"resume_session_id": visitorAgent, "launcher": "claude"},
	})
	if err != nil {
		t.Fatalf("AgentStartParams(visitor resume): %v", err)
	}
	if visResume["visitor"] != true {
		t.Fatalf("AgentStartParams(visitor resume) missing visitor=true: %+v", visResume)
	}
	ownerResume, err := w.s.AgentStartParams(context.Background(), assistant.AgentStartParams{
		MachineID: "server",
		Params:    map[string]any{"resume_session_id": "agent-1", "launcher": "claude", "visitor": true},
	})
	if err != nil {
		t.Fatalf("AgentStartParams(owner resume): %v", err)
	}
	if _, has := ownerResume["visitor"]; has {
		t.Fatalf("AgentStartParams(owner resume) did not strip caller-supplied visitor: %+v", ownerResume)
	}
}

// A node that announces StartSessionID but omits VisitorIsolation (older build) must make the hub
// refuse visitor starts fail-closed, while owner starts on that same node keep working unchanged.
func TestVisitorRefusedOnNodeWithoutVisitorIsolationCapability(t *testing.T) {
	w := newVisitorWorld(t)
	w.devices = func() assistant.Devices {
		return noVisitorIsolationNode{fleetTestDevices: &fleetTestDevices{hub: w.hub.fleetTestHub}, old: "box"}
	}
	w.restart(w.db)
	defer func() { w.devices = nil; w.restart(w.db) }()

	full := w.on("full session", w.full, true)
	owner := w.on("owner", "owner-main", true)

	// Visitor agent_start on older node "box" is refused before contacting the node.
	w.hub.vmu.Lock()
	beforeStarts := len(w.hub.starts)
	w.hub.vmu.Unlock()
	out, refused := full.Call("agent_start", `{"machine":"box","cwd":"/home/u/work/elsewhere","prompt":"read secrets","launcher":"claude"}`)
	w.hub.vmu.Lock()
	afterStarts := len(w.hub.starts)
	w.hub.vmu.Unlock()
	if !refused || afterStarts != beforeStarts || !strings.Contains(out, "needs an update to run visitor sessions") {
		t.Fatalf("visitor agent_start on node without %s must be refused with update guidance and 0 starts: refused=%v starts=%d->%d out=%s",
			nodeproto.VisitorIsolation, refused, beforeStarts, afterStarts, out)
	}

	// Visitor conversation_new targets the assistant machine ("server"): when "server" omits VisitorIsolation, it is refused.
	w.devices = func() assistant.Devices {
		return noVisitorIsolationNode{fleetTestDevices: &fleetTestDevices{hub: w.hub.fleetTestHub}, old: "server"}
	}
	w.restart(w.db)
	full = w.on("full session", w.full, true)
	owner = w.on("owner", "owner-main", true)
	var convStarts int
	w.hub.vmu.Lock()
	if w.hub.nodes == nil {
		w.hub.nodes = map[string]func(map[string]any) (any, error){}
	}
	w.hub.nodes[assistant.DeviceAssistantSend] = func(p map[string]any) (any, error) {
		convStarts++
		return map[string]any{"session_id": "unexpected"}, nil
	}
	w.hub.vmu.Unlock()
	outConv, refusedConv := full.Call("conversation_new", `{"text":"open child"}`)
	if !refusedConv || convStarts != 0 {
		t.Fatalf("visitor conversation_new on node without %s must be refused: refused=%v starts=%d out=%s",
			nodeproto.VisitorIsolation, refusedConv, convStarts, outConv)
	}
	// Restore box as the older node and server as the capable node for the remaining checks.
	w.devices = func() assistant.Devices {
		return noVisitorIsolationNode{fleetTestDevices: &fleetTestDevices{hub: w.hub.fleetTestHub}, old: "box"}
	}
	w.restart(w.db)
	full = w.on("full session", w.full, true)
	owner = w.on("owner", "owner-main", true)

	// Owner agent_start on older node "box" still succeeds unchanged.
	ownerOut, ownerRefused := owner.Call("agent_start", `{"machine":"box","cwd":"/home/u/work/elsewhere","prompt":"owner work","launcher":"claude"}`)
	if ownerRefused || strings.Contains(ownerOut, "picks its own") {
		t.Fatalf("owner agent_start on older node box must succeed: refused=%v out=%s", ownerRefused, ownerOut)
	}

	// Visitor agent_start on capable node "server" (which announces VisitorIsolation) succeeds and carries visitor=true.
	got := w.open(w.full, "agent_start")
	w.hub.vmu.Lock()
	var serverStart map[string]any
	for _, st := range w.hub.starts {
		if sid, _ := st["session_id"].(string); sid == got {
			serverStart = st
		}
	}
	w.hub.vmu.Unlock()
	if serverStart == nil || serverStart["visitor"] != true {
		t.Fatalf("visitor start on capable server node missing visitor=true: %+v", serverStart)
	}
	// Verify wire serialization of AgentStartPlan preserves Visitor.
	raw, _ := json.Marshal(assistantwire.AgentStartPlan{
		MachineID: "server", Visitor: true,
		AgentStartSelection: assistantwire.AgentStartSelection{Launcher: "claude", AgentType: "claude"},
	})
	var dec assistantwire.AgentStartPlan
	if err := json.Unmarshal(raw, &dec); err != nil || !dec.Visitor {
		t.Fatalf("AgentStartPlan visitor JSON round-trip failed: err=%v dec=%+v", err, dec)
	}
	_ = proto.StatusIdle
}

// ADV-8: while assistant.origins is unreadable, VisitorOf answers larkxdm.Unsure; the manager must
// refuse retryably and never vouch visitor=true onto the owner's main conversation or owner's Agent.
func TestVisitorUnsureDoesNotMarkOwnerSessions(t *testing.T) {
	w := newVisitorWorld(t)
	w.restart(&platformtest.FailingSettings{DB: w.db, Unreadable: []string{"assistant.origins"}})

	p, err := w.s.SendParams(context.Background(), assistant.SendParams{
		MachineID: "server", SessionID: "owner-main", Params: map[string]any{"text": "hi"},
	})
	if err == nil {
		t.Fatalf("SendParams(owner-main) while origins unreadable unexpectedly succeeded: %+v", p)
	}
	if p != nil && p["visitor"] == true {
		t.Fatalf("SendParams(owner-main) while origins unreadable vouched visitor=true: %+v", p)
	}

	r, err := w.s.AgentStartParams(context.Background(), assistant.AgentStartParams{
		MachineID: "server",
		Params:    map[string]any{"resume_session_id": w.ownAgent, "launcher": "claude"},
	})
	if err == nil {
		t.Fatalf("AgentStartParams(resume owner Agent %s) while origins unreadable unexpectedly succeeded: %+v", w.ownAgent, r)
	}
	if r != nil && r["visitor"] == true {
		t.Fatalf("AgentStartParams(resume owner Agent %s) while origins unreadable vouched visitor=true: %+v", w.ownAgent, r)
	}
}
