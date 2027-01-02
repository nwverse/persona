package supervisionpolicy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

func newAgentCallFake(target AgentCallTarget, found bool, err error) *fake {
	f := newFake()
	f.agentTarget, f.agentFound, f.agentErr = target, found, err
	return f
}

type fakeCallParams struct {
	sessionID string
	name      string
	args      json.RawMessage
	assistant bool
	guest     bool
}

func (p fakeCallParams) SessionID() string     { return p.sessionID }
func (p fakeCallParams) Name() string          { return p.name }
func (p fakeCallParams) Args() json.RawMessage { return p.args }
func (p fakeCallParams) Assistant() bool       { return p.assistant }
func (p fakeCallParams) Guest() bool           { return p.guest }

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
		host        *fake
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
			host:     newAgentCallFake(AgentCallTarget{}, false, nil),
			wantDeny: "",
		},
		{
			name:     "ledger read failure fails closed",
			call:     AgentCall{session: "leader", name: "agent_read", assistant: true, args: agentCallArgs(t, "box", "a1")},
			host:     newAgentCallFake(AgentCallTarget{}, false, errors.New("simulated ledger read failure")),
			wantDeny: "ledger is temporarily unavailable",
		},
		{
			name:     "main keeps access",
			call:     AgentCall{session: "conv1", name: "agent_read", assistant: true, args: agentCallArgs(t, "box", "a1")},
			host:     newAgentCallFake(AgentCallTarget{task: openTask, main: true}, true, nil),
			wantDeny: "",
		},
		{
			name:     "task without supervision block",
			call:     AgentCall{session: "side", name: "agent_send", assistant: true, args: agentCallArgs(t, "box", "a1")},
			host:     newAgentCallFake(AgentCallTarget{task: AgentTask{id: "t1", open: true}}, true, nil),
			wantDeny: "",
		},
		{
			name:     "current supervisor while open",
			call:     AgentCall{session: "leader", name: "agent_read", assistant: true, args: agentCallArgs(t, "box", "a1")},
			host:     newAgentCallFake(AgentCallTarget{task: openTask}, true, nil),
			wantDeny: "",
		},
		{
			name:     "former supervisor denied while open",
			call:     AgentCall{session: "side", name: "agent_read", assistant: true, args: agentCallArgs(t, "box", "a1")},
			host:     newAgentCallFake(AgentCallTarget{task: openTask}, true, nil),
			wantDeny: openMsg,
		},
		{
			name:     "background supervisor allowed",
			call:     AgentCall{session: "bg", name: "agent_send", assistant: true, args: agentCallArgs(t, "box", "a1")},
			host:     newAgentCallFake(AgentCallTarget{task: openTask, background: true}, true, nil),
			wantDeny: "",
		},
		{
			name:     "space governor allowed",
			call:     AgentCall{session: "space", name: "agent_read", assistant: true, args: agentCallArgs(t, "box", "a1")},
			host:     newAgentCallFake(AgentCallTarget{task: openTask, governsSpace: true}, true, nil),
			wantDeny: "",
		},
		{
			name:     "leader above task allowed",
			call:     AgentCall{session: "lead", name: "agent_read", assistant: true, args: agentCallArgs(t, "box", "a1")},
			host:     newAgentCallFake(AgentCallTarget{task: openTask, supervisorAbove: "lead"}, true, nil),
			wantDeny: "",
		},
		{
			name:     "closed task denies its former supervisor",
			call:     AgentCall{session: "leader", name: "agent_read", assistant: true, args: agentCallArgs(t, "box", "a1")},
			host:     newAgentCallFake(AgentCallTarget{task: closedTask}, true, nil),
			wantDeny: closedMsg,
		},
		{
			name:        "deprecated id alias is normalized before authorization",
			call:        AgentCall{session: "leader", name: "agent_read", assistant: true, args: json.RawMessage(`{"machine":"box","id":"a1"}`)},
			host:        newAgentCallFake(AgentCallTarget{task: closedTask}, true, nil),
			wantDeny:    closedMsg,
			wantMachine: "box",
			wantSession: "a1",
		},
		{
			name:        "case-insensitive agent_read keys are normalized before authorization",
			call:        AgentCall{session: "leader", name: "agent_read", assistant: true, args: json.RawMessage(`{"MACHINE":"box","Session_ID":"a1"}`)},
			host:        newAgentCallFake(AgentCallTarget{task: closedTask}, true, nil),
			wantDeny:    closedMsg,
			wantMachine: "box",
			wantSession: "a1",
		},
		{
			name:        "case-insensitive agent_send keys are normalized before authorization",
			call:        AgentCall{session: "leader", name: "agent_send", assistant: true, args: json.RawMessage(`{"Machine":"box","SESSION_ID":"a1","text":"continue"}`)},
			host:        newAgentCallFake(AgentCallTarget{task: closedTask}, true, nil),
			wantDeny:    closedMsg,
			wantMachine: "box",
			wantSession: "a1",
		},
		{
			name:     "conflicting id and session_id is rejected by the tool decoder, not authorized blind",
			call:     AgentCall{session: "leader", name: "agent_read", assistant: true, args: json.RawMessage(`{"machine":"box","id":"a1","session_id":"a2"}`)},
			host:     newAgentCallFake(AgentCallTarget{task: closedTask}, true, nil),
			wantDeny: "",
		},
		{
			// tail folding re-marshals the map in ASCII order: SESSION_ID sorts before session_id, so the handler's
			// last-key-wins target is "closed-agent". The gate must judge that same target, not "unbound-agent" (#41795).
			name:        "duplicate case keys reordered by tail fold resolve to the handler winner and are denied",
			call:        AgentCall{session: "leader", name: "agent_read", assistant: true, args: json.RawMessage(`{"machine":"box","session_id":"closed-agent","SESSION_ID":"unbound-agent","tail":1}`)},
			host:        newAgentCallFake(AgentCallTarget{task: closedTask}, true, nil),
			wantDeny:    closedMsg,
			wantMachine: "box",
			wantSession: "closed-agent",
		},
		{
			name:     "closed task still allows main",
			call:     AgentCall{session: "conv1", name: "agent_read", assistant: true, args: agentCallArgs(t, "box", "a1")},
			host:     newAgentCallFake(AgentCallTarget{task: closedTask, main: true}, true, nil),
			wantDeny: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := tc.host
			if host == nil {
				host = newFake()
			}
			got := AgentCallRefusal(t.Context(), host, tc.call)
			if tc.wantMachine != "" || tc.wantSession != "" {
				if host.gotAgentMachine != tc.wantMachine || host.gotAgentSession != tc.wantSession {
					t.Fatalf("host resolved target %q/%q, want %q/%q", host.gotAgentMachine, host.gotAgentSession, tc.wantMachine, tc.wantSession)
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

func TestComponentCallRefusalUsesUnifiedHostAndFailsClosedOnNilHost(t *testing.T) {
	closedTask := AgentTask{id: "t1", open: false, hasSupervision: true, supervisor: "leader"}
	p := fakeCallParams{sessionID: "leader", name: "agent_read", args: agentCallArgs(t, "box", "a1"), assistant: true}

	host := newAgentCallFake(AgentCallTarget{task: closedTask}, true, nil)
	if got := New(host).CallRefusal(t.Context(), "caller-box", p); !strings.Contains(got, "task this agent ran for has ended") {
		t.Fatalf("CallRefusal on closed task = %q, want closed refusal", got)
	}
	if host.gotAgentMachine != "box" || host.gotAgentSession != "a1" {
		t.Fatalf("CallRefusal resolved %q/%q, want box/a1", host.gotAgentMachine, host.gotAgentSession)
	}

	errHost := newAgentCallFake(AgentCallTarget{}, false, errors.New("ledger down"))
	if got := New(errHost).CallRefusal(t.Context(), "caller-box", p); !strings.Contains(got, "ledger is temporarily unavailable") {
		t.Fatalf("CallRefusal on ledger error = %q, want fail-closed refusal", got)
	}

	if got := New(nil).CallRefusal(t.Context(), "caller-box", p); !strings.Contains(got, "ledger is temporarily unavailable") {
		t.Fatalf("CallRefusal on nil host = %q, want fail-closed refusal", got)
	}
}

// agentReadHandlerArgs mirrors the strict agent_read handler schema in tools.go.
type agentReadHandlerArgs struct {
	Machine      string `json:"machine"`
	SessionID    string `json:"session_id"`
	Turns        int    `json:"turns"`
	IncludeTools bool   `json:"include_tools"`
	MaxBytes     int    `json:"max_bytes"`
	Mode         string `json:"mode"`
	Offset       *int   `json:"offset"`
}

// agentSendHandlerArgs mirrors the agent_send handler target fields; the extra RawMessage fields tolerate the
// handler's other typed arguments while leaving machine/session resolution identical.
type agentSendHandlerArgs struct {
	assistantwire.AgentSendInput
	CommunicationScope json.RawMessage `json:"communication_scope"`
	ReplyWake          json.RawMessage `json:"reply_wake"`
	Message            json.RawMessage `json:"message"`
	RawTask            json.RawMessage `json:"task"`
	Handoff            json.RawMessage `json:"handoff"`
}

var agentCallReadKeys = []string{
	"machine", "MACHINE", "Machine",
	"session_id", "SESSION_ID", "Session_Id", "SeSsIoN_Id",
	"id", "ID", "Id",
	"turns", "TURNS", "tail", "TAIL",
	"mode", "include_tools", "max_bytes", "offset", "note", "extra",
}

var agentCallSendKeys = []string{
	"machine", "MACHINE", "Machine",
	"session_id", "SESSION_ID", "Session_Id",
	"id", "ID", "Id",
	"text", "TEXT", "effort", "wait", "communication_scope", "inbox_item", "resume", "extra",
}

func agentCallJSONValue(t *rapid.T) json.RawMessage {
	switch rapid.IntRange(0, 7).Draw(t, "value kind") {
	case 0:
		raw, _ := json.Marshal(rapid.SampledFrom([]string{"box", "closed-agent", "unbound-agent", "a1", "", "x"}).Draw(t, "string"))
		return raw
	case 1:
		return json.RawMessage(strconv.Itoa(rapid.IntRange(-3, 9).Draw(t, "integer")))
	case 2:
		return json.RawMessage(rapid.SampledFrom([]string{"true", "false", "null"}).Draw(t, "literal"))
	case 3:
		raw, _ := json.Marshal(map[string]any{"n": rapid.IntRange(0, 5).Draw(t, "n")})
		return raw
	case 4:
		raw, _ := json.Marshal([]any{rapid.IntRange(0, 3).Draw(t, "n")})
		return raw
	case 5:
		return json.RawMessage(`"unterminated`)
	case 6:
		return json.RawMessage(`{broken`)
	default:
		return json.RawMessage(`undefined`)
	}
}

func randomAgentCallArgs(t *rapid.T, keys []string) json.RawMessage {
	switch rapid.IntRange(0, 4).Draw(t, "payload shape") {
	case 1:
		return json.RawMessage(rapid.SampledFrom([]string{
			`["box","a1"]`, `"box"`, `42`, `true`, `null`, ``, `   `,
		}).Draw(t, "non-object"))
	case 2:
		return json.RawMessage(`{`)
	case 3:
		return json.RawMessage(`{"machine":"box","session_id":"a1",`)
	default:
		var buf bytes.Buffer
		buf.WriteByte('{')
		for i := range rapid.IntRange(1, 8).Draw(t, "pair count") {
			if i > 0 {
				buf.WriteByte(',')
			}
			key := rapid.SampledFrom(keys).Draw(t, "key")
			rawKey, _ := json.Marshal(key)
			buf.Write(rawKey)
			buf.WriteByte(':')
			buf.Write(agentCallJSONValue(t))
		}
		buf.WriteByte('}')
		if rapid.Bool().Draw(t, "trailing tokens") {
			buf.WriteString(rapid.SampledFrom([]string{` {"x":1}`, ` garbage`, `,`}).Draw(t, "suffix"))
		}
		return buf.Bytes()
	}
}

func agentCallFor(name string, raw json.RawMessage, host *fake) string {
	return AgentCallRefusal(context.Background(), host, AgentCall{
		machine: "caller-box", session: "caller-side", name: name, assistant: true, args: raw,
	})
}

// TestRapidAgentReadGateTargetMatchesHandler proves the live gate hands the host exactly the target the strict
// agent_read handler resolves for arbitrary JSON, including duplicate case-insensitive keys and alias folds (#41795).
func TestRapidAgentReadGateTargetMatchesHandler(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		raw := randomAgentCallArgs(rt, agentCallReadKeys)
		var handler agentReadHandlerArgs
		if err := reqbody.DecodeAgentReadArgs(raw, &handler); err != nil {
			return
		}
		if strings.TrimSpace(handler.SessionID) == "" {
			return
		}
		host := newAgentCallFake(AgentCallTarget{}, false, nil)
		_ = agentCallFor("agent_read", raw, host)
		if host.gotAgentMachine != handler.Machine || host.gotAgentSession != handler.SessionID {
			rt.Fatalf("gate target %q/%q != handler %q/%q for %s",
				host.gotAgentMachine, host.gotAgentSession, handler.Machine, handler.SessionID, raw)
		}
	})
}

// TestRapidAgentSendGateTargetMatchesHandler is the agent_send equivalent; its handler uses ordinary JSON matching
// over AgentSendInput (no id alias), and the gate must resolve the same target.
func TestRapidAgentSendGateTargetMatchesHandler(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		raw := randomAgentCallArgs(rt, agentCallSendKeys)
		var handler agentSendHandlerArgs
		if err := json.Unmarshal(raw, &handler); err != nil {
			return
		}
		if strings.TrimSpace(string(handler.SessionID)) == "" {
			return
		}
		host := newAgentCallFake(AgentCallTarget{}, false, nil)
		_ = agentCallFor("agent_send", raw, host)
		if host.gotAgentMachine != handler.Machine || host.gotAgentSession != string(handler.SessionID) {
			rt.Fatalf("gate target %q/%q != handler %q/%q for %s",
				host.gotAgentMachine, host.gotAgentSession, handler.Machine, handler.SessionID, raw)
		}
	})
}
