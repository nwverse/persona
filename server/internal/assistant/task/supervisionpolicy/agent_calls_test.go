package supervisionpolicy

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

type fakeAgentCallHost struct {
	target     AgentCallTarget
	found      bool
	err        error
	gotMachine string
	gotSession string
}

func (h *fakeAgentCallHost) AgentCallTarget(_ context.Context, _, _, machine, session string) (AgentCallTarget, bool, error) {
	h.gotMachine, h.gotSession = machine, session
	return h.target, h.found, h.err
}

func agentCallArgs(t *testing.T, machine, session string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"machine": machine, "session_id": session})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestAgentCallRefusal covers the live authority chain and the two fail-closed messages. The fold route has already
// rewritten name/args before this decision, and the via marker never reaches it (#41245).
func TestAgentCallRefusal(t *testing.T) {
	const (
		openMsg   = "another conversation now supervises"
		closedMsg = "task this agent ran for has ended"
	)
	openTask := AgentTask{id: "t1", open: true, hasSupervision: true, supervisor: "leader"}
	closedTask := AgentTask{id: "t1", open: false, hasSupervision: true, supervisor: "leader"}

	for _, tc := range []struct {
		name        string
		call        AgentCall
		host        *fakeAgentCallHost
		wantDeny    string // substring; "" means allowed
		wantMachine string // target args the gate must hand the host
		wantSession string
	}{
		{name: "not assistant", call: AgentCall{name: "agent_read", assistant: false}, wantDeny: ""},
		{name: "guest", call: AgentCall{name: "agent_read", assistant: true, guest: true}, wantDeny: ""},
		{name: "no session", call: AgentCall{name: "agent_read", assistant: true}, wantDeny: ""},
		{name: "other tool", call: AgentCall{session: "side", name: "task_get", assistant: true}, wantDeny: ""},
		{
			name:     "bad args",
			call:     AgentCall{session: "side", name: "agent_read", assistant: true, args: json.RawMessage(`{}`)},
			wantDeny: "",
		},
		{
			name:     "target unresolved or no task binding",
			call:     AgentCall{session: "side", name: "agent_read", assistant: true, args: agentCallArgs(t, "box", "a1")},
			host:     &fakeAgentCallHost{found: false},
			wantDeny: "",
		},
		{
			name:     "ledger read failure fails closed",
			call:     AgentCall{session: "leader", name: "agent_read", assistant: true, args: agentCallArgs(t, "box", "a1")},
			host:     &fakeAgentCallHost{err: errors.New("simulated ledger read failure")},
			wantDeny: "ledger is temporarily unavailable",
		},
		{
			name:     "main keeps access",
			call:     AgentCall{session: "conv1", name: "agent_read", assistant: true, args: agentCallArgs(t, "box", "a1")},
			host:     &fakeAgentCallHost{found: true, target: AgentCallTarget{task: openTask, main: true}},
			wantDeny: "",
		},
		{
			name:     "task without supervision block",
			call:     AgentCall{session: "side", name: "agent_send", assistant: true, args: agentCallArgs(t, "box", "a1")},
			host:     &fakeAgentCallHost{found: true, target: AgentCallTarget{task: AgentTask{id: "t1", open: true}}},
			wantDeny: "",
		},
		{
			name:     "current supervisor while open",
			call:     AgentCall{session: "leader", name: "agent_read", assistant: true, args: agentCallArgs(t, "box", "a1")},
			host:     &fakeAgentCallHost{found: true, target: AgentCallTarget{task: openTask}},
			wantDeny: "",
		},
		{
			name:     "former supervisor denied while open",
			call:     AgentCall{session: "side", name: "agent_read", assistant: true, args: agentCallArgs(t, "box", "a1")},
			host:     &fakeAgentCallHost{found: true, target: AgentCallTarget{task: openTask}},
			wantDeny: openMsg,
		},
		{
			name:     "background supervisor allowed",
			call:     AgentCall{session: "bg", name: "agent_send", assistant: true, args: agentCallArgs(t, "box", "a1")},
			host:     &fakeAgentCallHost{found: true, target: AgentCallTarget{task: openTask, background: true}},
			wantDeny: "",
		},
		{
			name:     "space governor allowed",
			call:     AgentCall{session: "space", name: "agent_read", assistant: true, args: agentCallArgs(t, "box", "a1")},
			host:     &fakeAgentCallHost{found: true, target: AgentCallTarget{task: openTask, governsSpace: true}},
			wantDeny: "",
		},
		{
			name:     "leader above task allowed",
			call:     AgentCall{session: "lead", name: "agent_read", assistant: true, args: agentCallArgs(t, "box", "a1")},
			host:     &fakeAgentCallHost{found: true, target: AgentCallTarget{task: openTask, supervisorAbove: "lead"}},
			wantDeny: "",
		},
		{
			name:     "closed task denies its former supervisor",
			call:     AgentCall{session: "leader", name: "agent_read", assistant: true, args: agentCallArgs(t, "box", "a1")},
			host:     &fakeAgentCallHost{found: true, target: AgentCallTarget{task: closedTask}},
			wantDeny: closedMsg,
		},
		{
			name:        "deprecated id alias is normalized before authorization",
			call:        AgentCall{session: "leader", name: "agent_read", assistant: true, args: json.RawMessage(`{"machine":"box","id":"a1"}`)},
			host:        &fakeAgentCallHost{found: true, target: AgentCallTarget{task: closedTask}},
			wantDeny:    closedMsg,
			wantMachine: "box",
			wantSession: "a1",
		},
		{
			name:        "case-insensitive agent_read keys are normalized before authorization",
			call:        AgentCall{session: "leader", name: "agent_read", assistant: true, args: json.RawMessage(`{"MACHINE":"box","Session_ID":"a1"}`)},
			host:        &fakeAgentCallHost{found: true, target: AgentCallTarget{task: closedTask}},
			wantDeny:    closedMsg,
			wantMachine: "box",
			wantSession: "a1",
		},
		{
			name:        "case-insensitive agent_send keys are normalized before authorization",
			call:        AgentCall{session: "leader", name: "agent_send", assistant: true, args: json.RawMessage(`{"Machine":"box","SESSION_ID":"a1","text":"continue"}`)},
			host:        &fakeAgentCallHost{found: true, target: AgentCallTarget{task: closedTask}},
			wantDeny:    closedMsg,
			wantMachine: "box",
			wantSession: "a1",
		},
		{
			name:     "conflicting id and session_id is rejected by the tool decoder, not authorized blind",
			call:     AgentCall{session: "leader", name: "agent_read", assistant: true, args: json.RawMessage(`{"machine":"box","id":"a1","session_id":"a2"}`)},
			host:     &fakeAgentCallHost{found: true, target: AgentCallTarget{task: closedTask}},
			wantDeny: "",
		},
		{
			name:     "closed task still allows main",
			call:     AgentCall{session: "conv1", name: "agent_read", assistant: true, args: agentCallArgs(t, "box", "a1")},
			host:     &fakeAgentCallHost{found: true, target: AgentCallTarget{task: closedTask, main: true}},
			wantDeny: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := tc.host
			if host == nil {
				host = &fakeAgentCallHost{}
			}
			got := AgentCallRefusal(t.Context(), host, tc.call)
			if tc.wantMachine != "" || tc.wantSession != "" {
				if host.gotMachine != tc.wantMachine || host.gotSession != tc.wantSession {
					t.Fatalf("host resolved target %q/%q, want %q/%q", host.gotMachine, host.gotSession, tc.wantMachine, tc.wantSession)
				}
			}
			if tc.wantDeny == "" {
				if got != "" {
					t.Fatalf("want allow, got %q", got)
				}
				return
			}
			if got == "" || !strings.Contains(got, tc.wantDeny) {
				t.Fatalf("want refusal containing %q, got %q", tc.wantDeny, got)
			}
		})
	}
}
