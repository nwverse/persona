package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/hooks/hookreceipt"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Record the actual boundary calls. The expected prefixes make an extra call
// after refusal as visible as a missing check before it.
type dispatchTrace struct {
	*permissionRun
	state *State
	stop  string
	steps []string
}

func (d *dispatchTrace) step(name string) bool {
	d.steps = append(d.steps, name)
	return d.stop == name
}
func (d *dispatchTrace) Readonly(_ context.Context, _ nodeclient.Request, in hookwire.Input) (EventOutput, bool) {
	if !d.state.InFlight(string(in.SessionID)) {
		panic("unguarded readonly check")
	}
	return Event("refused"), d.step("readonly")
}
func (d *dispatchTrace) ExecutionBoundary(context.Context, nodeclient.Request, hookwire.Input) (EventOutput, bool) {
	return Event("refused"), d.step("boundary")
}
func (d *dispatchTrace) MaskedPane(string, string) bool      { return d.step("pane") }
func (d *dispatchTrace) Blocked(string, string) bool         { return d.step("folder") }
func (d *dispatchTrace) HasRecord(string) bool               { return d.step("record") }
func (d *dispatchTrace) IsAssistant(hookwire.Input) bool     { return d.step("assistant") }
func (d *dispatchTrace) IsVisitor(hookwire.Input) bool       { return d.step("visitor") }
func (d *dispatchTrace) TaskForm(string) (string, string)    { return "", "" }
func (d *dispatchTrace) ObserveProcess(hookwire.Input, bool) { d.step("process") }
func (d *dispatchTrace) ViewStop(context.Context, bool, hookwire.Input) EventOutput {
	if d.step("view") {
		return Event("repair")
	}
	return EventOutput{}
}
func (d *dispatchTrace) LiveTurnHook(hookwire.Input)                   { d.step("live") }
func (d *dispatchTrace) NotePersonaHook(string, int)                   { d.step("owner") }
func (d *dispatchTrace) FollowClaudeResumeMode(string, string, bool)   { d.step("mode") }
func (d *dispatchTrace) DrivesPane(string) bool                        { d.step("host"); return true }
func (d *dispatchTrace) BindPaneSeen(string, string, func() time.Time) { d.step("bind") }
func (d *dispatchTrace) NoteSessionStart(string, string)               { d.step("start") }
func (d *dispatchTrace) ResumeOnSessionStart(string, string)           { d.step("resume") }
func (d *dispatchTrace) RememberTranscript(hookwire.Input)             { d.step("transcript") }
func (d *dispatchTrace) Categories(string)                             { d.step("categories") }
func (d *dispatchTrace) PostToolWrites(hookwire.Input)                 { d.step("writes") }
func (d *dispatchTrace) Probe() []proto.Session                        { d.step("probe"); return nil }

func TestLiveHookShortCircuitOrder(t *testing.T) {
	const sid = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	for _, tc := range []struct {
		name, stop, want     string
		report, readonlyOnly bool
	}{
		{"readonly", "readonly", "readonly", false, false},
		{"boundary", "boundary", "readonly boundary", false, false},
		{"only", "", "readonly boundary", false, true},
		{"masked pane", "pane", "readonly boundary pane", true, false},
		{"masked folder", "folder", "readonly boundary pane folder", true, false},
		{"owned report", "record", "readonly boundary pane folder record", true, false},
		{"assistant report", "assistant", "readonly boundary pane folder record assistant", true, false},
		{"other report", "", "readonly boundary pane folder record assistant process view", true, false},
		{"view repair", "view", "readonly boundary pane folder process view", false, false},
		{"offline prompt", "", "readonly boundary pane folder process view live categories", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := NewState(NewTurns(nil))
			trace := &dispatchTrace{state: &state, stop: tc.stop}
			d := state.Observation(trace, trace, trace).Live(nil, false, trace).WithEvents(trace, trace, nil, nil).WithTools(Tools{approvals: NewApprovals(&Authorizer{}, &Questions{}, &hookreceipt.Queue{})})
			raw, _ := json.Marshal(hookwire.Input{SessionID: sid, HookEventName: "UserPromptSubmit"})
			out, err := d.Handle(t.Context(), nodeclient.Request{Input: raw, ReportOnly: tc.report, ReadonlyOnly: tc.readonlyOnly}, nil, nil)
			if got := strings.Join(trace.steps, " "); got != tc.want || err != nil || state.InFlight(sid) {
				t.Fatalf("calls %q, error %v, still in flight %v", got, err, state.InFlight(sid))
			}
			if (out != nil) != (tc.stop == "readonly" || tc.stop == "boundary" || tc.stop == "view") {
				t.Fatalf("unexpected reply %#v", out)
			}
		})
	}
	for _, enforced := range []bool{false, true} {
		out, err := (Dispatcher{}).Handle(t.Context(), nodeclient.Request{Input: json.RawMessage("{"), DispatchReadonly: enforced}, nil, nil)
		decision, _ := out.(Decision)
		if err != nil || enforced && (decision.verdict != verdictDeny || decision.reason == "") || !enforced && out != nil {
			t.Fatalf("malformed input, enforced %v: %#v %v", enforced, out, err)
		}
	}
}

func (d *dispatchTrace) ResumeRefusal(string) (string, bool) { return "resume", d.step("recovery") }
func (d *dispatchTrace) Deny(string, string, time.Time) (string, bool) {
	return "answer", d.step("reply")
}
func (d *dispatchTrace) EnterPlanMode(string, string) { d.step("plan") }
func (d *dispatchTrace) ClearPlanSelfEntered(string)  { d.step("clear") }
func (d *dispatchTrace) VisibleTool(context.Context, string, string, string) bool {
	return !d.step("visibility")
}
func (d *dispatchTrace) RestrictedTool(string, string) string { d.step("restricted"); return "" }
func (d *dispatchTrace) ComputerTool(context.Context, hookwire.Input) (string, bool) {
	d.step("computer")
	return "", false
}
func (d *dispatchTrace) PasswordCommand(string) bool        { return d.step("password") }
func (d *dispatchTrace) DocumentWrite(json.RawMessage) bool { return d.step("document") }
func (d *dispatchTrace) Loaded() bool                       { return !d.step("unloaded") }
func (d *dispatchTrace) Tainted(string) bool                { return d.step("taint") }
func (d *dispatchTrace) Constrained(string) bool            { return d.step("constraint") }
func (d *dispatchTrace) Lookup(string, string, bool) (bool, bool, string, []string, string) {
	return d.step("guest"), false, "", nil, ""
}
func (d *dispatchTrace) CardDirectory(hookwire.Input) (string, string) {
	d.step("directory")
	return "/work", ""
}
func (d *dispatchTrace) TranscriptTitle(string) string { d.step("title"); return "" }

func TestPreToolOrderAndBashFastPath(t *testing.T) {
	const head = "readonly boundary pane folder process view owner host bind transcript recovery"
	for _, tc := range []struct{ tool, block, want string }{
		{"EnterPlanMode", "recovery", head},
		{"EnterPlanMode", "reply", head + " reply"},
		{"EnterPlanMode", "", head + " reply plan guest directory title restricted computer"},
		{"mcp__persona__todo_list", "visibility", head + " reply visibility"},
		{"Bash", "", head + " reply guest password document unloaded visitor assistant taint constraint"},
	} {
		t.Run(tc.tool+" "+tc.block, func(t *testing.T) {
			state := NewState(NewTurns(nil))
			trace := &dispatchTrace{state: &state, stop: tc.block}
			tools := NewTools(Approvals{session: trace}, trace, trace, trace).WithBash(nil, trace, trace).WithCards(trace, 0, nil)
			d := state.Observation(trace, trace, trace).Live(&rpc.Peer{}, false, trace).WithEvents(trace, trace, nil, nil).WithTools(tools)
			raw, _ := json.Marshal(hookwire.Input{SessionID: "abcdeaaa", HookEventName: "PreToolUse", ToolName: tc.tool, ToolInput: hookwire.Payload(`{"command":"echo hello"}`)})
			// Resume suppresses transport delivery but must still bind the live pane.
			out, err := d.Handle(t.Context(), nodeclient.Request{Input: raw, Resume: true}, nil, nil)
			if got := strings.Join(trace.steps, " "); got != tc.want || err != nil || (out != nil) != (tc.block != "") {
				t.Fatalf("calls %q, reply %#v, error %v", got, out, err)
			}
		})
	}
	for _, risk := range []string{"guest", "visitor", "assistant", "taint", "constraint", "password", "document", "unloaded", "boundary", "computer"} {
		t.Run(risk, func(t *testing.T) {
			trace := &dispatchTrace{stop: risk}
			tools := Tools{approvals: Approvals{session: trace}, risk: trace}
			cmd := "echo hello"
			if risk == "computer" {
				cmd = "cua-driver click"
			}
			raw, _ := json.Marshal(struct{ Command string }{cmd})
			if tools.fastBash(nodeclient.Request{WriteBoundary: risk == "boundary"}, hookwire.Input{HookEventName: "PreToolUse", ToolName: "Bash", ToolInput: raw}, risk == "guest") {
				t.Fatal("skipped review")
			}
		})
	}
}

type approvalTrace struct {
	*permissionRun
	in                   hookwire.Input
	stopped, modeChanged bool
}

func (p *approvalTrace) PrepareExitPlan(string, []byte, *proto.Interaction) {}
func (p *approvalTrace) WatchPlan(string, time.Duration, time.Duration, func()) func() {
	return func() { p.stopped = true }
}
func (p *approvalTrace) ResolvePlanApproval(string, string, proto.Interaction, proto.Resolution, bool) string {
	p.modeChanged = true
	return "default"
}
func (p *approvalTrace) Ask(context.Context, proto.Interaction) (proto.Resolution, bool, error) {
	if p.decided != "" {
		p.auth.Decide(p.in, time.Now())
	}
	return p.res, p.answered, p.err
}
func TestApprovalTerminalRaces(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		answer               permissionAnswers
		planErr, questionErr error
	}{
		{"timeout", permissionAnswers{}, nil, nil},
		{"disconnected", permissionAnswers{err: ErrDisconnected}, ErrDisconnected, ErrDisconnected},
		{"terminal and disconnect", permissionAnswers{err: ErrDisconnected, decided: "during"}, ErrDisconnected, nil},
		{"terminal first", permissionAnswers{decided: "during", answered: true, res: proto.Resolution{Approve: proto.Bool(true), Cancel: true, Allow: proto.Bool(true)}}, nil, nil},
	} {
		for _, tool := range []string{"ExitPlanMode", "AskUserQuestion", "Bash"} {
			t.Run(tc.name+"/"+tool, func(t *testing.T) {
				in := hookwire.Input{SessionID: "abcd1234", HookEventName: "PermissionRequest", ToolName: tool, ToolInput: hookwire.Payload(`{"questions":[{"question":"Which one?"}]}`)}
				trace := &approvalTrace{permissionRun: &permissionRun{permissionAnswers: tc.answer}, in: in}
				a := NewApprovals(&trace.auth, &Questions{}, &hookreceipt.Queue{}).WithPermission(trace, trace, trace).WithTerminal(trace, nil, 0, 0)
				ix := proto.Interaction{ID: "ix_card", ToolName: tool, SessionID: string(in.SessionID), ToolInput: json.RawMessage(in.ToolInput)}
				var out any
				var err error
				want := tc.questionErr
				switch tool {
				case "ExitPlanMode":
					out, err = a.exitPlan(t.Context(), in, ix)
					want = tc.planErr
				case "AskUserQuestion":
					out, err = a.askQuestion(t.Context(), nil, nodeclient.Request{}, in, ix)
				default:
					out, err = PermissionOutput(DecidePermission(t.Context(), a.auth, trace, trace, trace, in, ix))
				}
				if !errors.Is(err, want) || out != nil || trace.stopped || trace.modeChanged {
					t.Fatalf("output %#v, error %v, stopped %v, mode changed %v", out, err, trace.stopped, trace.modeChanged)
				}
			})
		}
	}
}
