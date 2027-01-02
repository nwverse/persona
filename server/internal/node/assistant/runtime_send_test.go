package assistant

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

// host is a runtime that has every capability but those it lacks.
type host struct {
	agent          string
	bare, noRouter bool // no field for the policy; no router isolation
}

func (h host) Agent() string                     { return h.agent }
func (h host) RemoteAgent() bool                 { return false }
func (h host) RouterIsolation() bool             { return !h.noRouter }
func (h host) SupervisionPolicy() bool           { return !h.bare }
func (h host) SupervisionPolicyRotates() bool    { return true }
func (h host) OpeningRecord() bool               { return true }
func (h host) CanPreparePiVisitor(l string) bool { return h.agent == "pi" && l == "pi-web" }

func codeOf(err error) string {
	var coded *rpc.Error
	if errors.As(err, &coded) {
		return coded.Code
	}
	return ""
}

// A visitor goes to Antigravity only where it keeps the conversation apart. Pi has no such way: there a visitor's
// conversation is prepared, without input, and goes on.
func TestAVisitorIsRefusedByTheRuntimesAgent(t *testing.T) {
	visitor := RuntimeSender{visitor: true}
	prepared := sessionassistant.WithNewID(t.Context(), "new")
	for _, tc := range []struct {
		name            string
		ctx             context.Context
		agent           string
		message         RuntimeMessage
		apart, recorded bool
		want            error
		isolated        bool
	}{
		{name: "agy apart", ctx: t.Context(), agent: "agy", message: NewRuntimeMessage("conv", "agy", "", true), apart: true, recorded: true, isolated: true},
		{name: "agy not apart", ctx: t.Context(), agent: "agy", message: NewRuntimeMessage("conv", "agy", "", true), recorded: true, want: nodekit.ErrVisitorMismatch},
		{name: "a start on agy not apart", ctx: t.Context(), agent: "agy", message: NewRuntimeMessage("", "agy", "", true), recorded: true, want: nodekit.ErrVisitorMismatch},
		{name: "a start on agy that names no runtime", ctx: t.Context(), agent: "agy", message: NewRuntimeMessage("", "agy", "", true), apart: true, recorded: true, want: nodekit.ErrVisitorUnnamed, isolated: true},
		{name: "pi goes on", ctx: t.Context(), agent: "pi", message: NewRuntimeMessage("conv", "pi-web", "", true), recorded: true},
		{name: "pi prepared", ctx: prepared, agent: "pi", message: NewRuntimeMessage("", "pi-web", "", false), recorded: true},
		{name: "pi with input", ctx: prepared, agent: "pi", message: NewRuntimeMessage("", "pi-web", "", true), recorded: true, want: nodekit.ErrVisitorMismatch},
		{name: "pi without an id", ctx: t.Context(), agent: "pi", message: NewRuntimeMessage("", "pi-web", "", false), recorded: true, want: nodekit.ErrVisitorMismatch},
		{name: "pi without records", ctx: prepared, agent: "pi", message: NewRuntimeMessage("", "pi-web", "", false), want: nodekit.ErrVisitorMismatch},
		{name: "another pi launcher", ctx: prepared, agent: "pi", message: NewRuntimeMessage("", "pi", "", false), recorded: true, want: nodekit.ErrVisitorMismatch},
		{name: "another agent", ctx: t.Context(), agent: "claude", message: NewRuntimeMessage("conv", "work", "", true), recorded: true},
	} {
		s := visitor
		if err := s.AdmitVisitor(tc.ctx, host{agent: tc.agent}, tc.message, tc.apart, tc.recorded); !errors.Is(err, tc.want) || (err == nil) != (tc.want == nil) {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
		if s.Isolated() != tc.isolated {
			t.Errorf("%s: isolated = %v, want %v", tc.name, s.Isolated(), tc.isolated)
		}
	}
}

type noFiles struct{}

func (noFiles) GuestLocation(string, bool) (string, bool, bool) { return "", false, false }
func (noFiles) TranscriptOf(string) string                      { return "" }

// A start that gives an empty list of tools is a guest's without a tool, not the owner's.
func TestTheSenderIsReadFromTheStartAndTheRecords(t *testing.T) {
	dir := t.TempDir()
	paths := assistantguest.NewPaths(dir, dir, func() ([]string, sessionassistant.ProjectMarkers) { return nil, sessionassistant.ProjectMarkers{} },
		sessionassistant.DefaultPathResolver(), &sessionassistant.GuestDirMemo{})
	rows := recordtest.New(map[string]recordtest.Row{"guest": {Guest: []string{"Read"}, GuestKind: "guest"}})
	sessions := assistantguest.NewSessions(paths, rows, noFiles{}, func(string, bool) string { return "" }, "/")
	sender := func(ctx context.Context, id string, visitor bool) RuntimeSender {
		return NewRuntimeSender(ctx, sessions, paths, id, "", visitor)
	}

	if s := sender(t.Context(), "", false); s.Foreign() || s.Scoped() {
		t.Errorf("the owner's start: %+v", s)
	}
	none := sender(nodekit.WithGuestSpec(t.Context(), []string{}, "", nil), "", true)
	if !none.Guest() || none.Visitor() || len(none.Tools()) != 0 {
		t.Errorf("a start without a tool: %+v, want a guest", none)
	}
	if err := none.AdmitGuest(paths, dir, false); !errors.Is(err, assistantguest.ErrAgent) {
		t.Errorf("a runtime that keeps nobody apart takes a guest: %v", err)
	}
	if s := sender(t.Context(), "guest", false); !s.Guest() || !slices.Equal(s.Tools(), []string{"Read"}) || s.Kind() == "" {
		t.Errorf("a recorded guest: %+v", s)
	}
	s := sender(t.Context(), "", true)
	if !s.Visitor() || s.Guest() {
		t.Errorf("a recorded visitor: %+v", s)
	}
	s.HoldVisitor([]string{"Read"})
	if s.Kind() != sessionassistant.GuestVisitor || !slices.Equal(s.Tools(), []string{"Read"}) {
		t.Errorf("a visitor held to its tools: %+v", s)
	}
}

func TestARouteAdmitsWhatItsRuntimeGives(t *testing.T) {
	orchestrated := modelswitch.Execution{Orchestrator: &proto.OrchestratorConfig{Planner: "m"}}
	for _, tc := range []struct {
		name  string
		route RuntimeRoute
		e     modelswitch.Execution
		tier  string
		guest bool
		want  string // a code, or the message of an error without one
	}{
		{name: "its own runtime", route: NewRuntimeRoute("conv", "agy", true, true, true)},
		{name: "a new conversation", route: NewRuntimeRoute("", "agy", true, true, false)},
		{name: "its runtime, away", route: NewRuntimeRoute("conv", "", false, false, true)},
		{name: "another agent", route: NewRuntimeRoute("conv", "agy", true, true, false), want: proto.CodeLauncherIncompatible},
		{name: "a tier before all", route: NewRuntimeRoute("conv", "agy", false, false, false), e: orchestrated, tier: "fast", want: "assistant_service_tier_unsupported"},
		{name: "a config dir", route: NewRuntimeRoute("conv", "agy", true, true, true), e: modelswitch.Execution{ConfigDir: "/c"}, want: assistantwire.ConfigDirClaudeOnly},
		{name: "a guest's config dir", route: NewRuntimeRoute("conv", "agy", true, true, true), e: modelswitch.Execution{ConfigDir: "/c"}, guest: true},
		{name: "orchestrated, away", route: NewRuntimeRoute("conv", "agy", false, false, true), e: orchestrated, want: ErrRouteAway.Error()},
		{name: "orchestrated elsewhere", route: NewRuntimeRoute("conv", "dsh", true, false, true), e: orchestrated, want: "unsupported"},
	} {
		got, err := "", tc.route.Admit(t.Context(), tc.e, tc.tier, tc.guest)
		if err != nil {
			if got = codeOf(err); got == "" {
				got = err.Error()
			}
		}
		if got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestTermsFollowTheSenderAndTheRuntime(t *testing.T) {
	owner, conv := RuntimeSender{}, NewRuntimeMessage("conv", "agy", "", true)
	agy := host{agent: "agy"}

	guest := NewRuntimeTerms(agy, NewRuntimeMessage("conv", "agy", modelswitch.OriginInbox, true), RuntimeSender{guest: true}, "auto", "policy", "style")
	if guest.Mode() != proto.ModeDefault || guest.policy != "" || guest.style != "" || guest.Inbox() || guest.DropsAuto() {
		t.Errorf("a guest's terms carry the owner's: %+v", guest)
	}

	inbox := NewRuntimeTerms(agy, NewRuntimeMessage("", "agy", modelswitch.OriginInbox, true), owner, "auto", "", "")
	if err := inbox.AdmitInbox(t.Context(), true); err != nil || inbox.Mode() != proto.ModeDefault {
		t.Errorf("an attested Inbox message: mode %q, %v", inbox.Mode(), err)
	}
	if err := inbox.AdmitInbox(t.Context(), false); codeOf(err) != proto.CodeLauncherIncompatible {
		t.Errorf("an unattested Inbox message: %v", err)
	}

	bare := NewRuntimeTerms(host{agent: "dsh", bare: true}, conv, owner, "", "policy", "style")
	if !bare.LosePolicy() || bare.policy != "" || bare.LosePolicy() {
		t.Errorf("a runtime without the field keeps the policy: %+v", bare)
	}
	if err := bare.Settle(t.Context(), host{agent: "dsh", bare: true}, record.View{}, modelswitch.Execution{}, false, false); err != nil || bare.style != "" {
		t.Errorf("a runtime without the field keeps the style: %q, %v", bare.style, err)
	}

	router := NewRuntimeTerms(agy, conv, owner, "", "", "")
	e := modelswitch.Execution{SessionProfile: assistantwire.SessionProfileRouter}
	if err := router.Settle(t.Context(), host{agent: "agy", noRouter: true}, record.View{}, e, false, false); codeOf(err) != assistantwire.CodeRouterRuntimeUnsupported {
		t.Errorf("a runtime without router isolation: %v", err)
	}
	if err := router.Settle(t.Context(), agy, record.View{}, e, false, false); err != nil || !router.Router() || router.DropsAuto() {
		t.Errorf("a router's terms: %+v, %v", router, err)
	}
	if req := router.Request(); req.Profile != string(assistantwire.SessionProfileRouter) || req.BuiltinTools == nil {
		t.Errorf("a router's request: %+v", req)
	}
}

func TestAnAnswerThatBreaksOutIsNotTaken(t *testing.T) {
	conv := NewRuntimeMessage("conv", "agy", "", true)
	for _, tc := range []struct {
		name     string
		terms    RuntimeTerms
		said     agentexec.SendAnswer
		asked    string
		bypassed bool
		broken   bool
	}{
		{name: "the owner's, downgraded", terms: RuntimeTerms{message: conv, agy: true}, said: agentexec.SendAnswer{PermissionMode: proto.ModeBypass}, asked: "auto", bypassed: true},
		{name: "the owner's, bypass asked for", terms: RuntimeTerms{message: conv, agy: true}, said: agentexec.SendAnswer{PermissionMode: proto.ModeBypass}, asked: proto.ModeBypass},
		{name: "another agent's", terms: RuntimeTerms{message: conv}, said: agentexec.SendAnswer{PermissionMode: proto.ModeBypass}, asked: "auto"},
		{name: "a guest's", terms: RuntimeTerms{message: conv, agy: true, sender: RuntimeSender{guest: true}}, said: agentexec.SendAnswer{PermissionMode: "auto"}, broken: true},
		{name: "an isolated visitor's", terms: RuntimeTerms{message: conv, agy: true, sender: RuntimeSender{visitor: true, isolated: true}}, said: agentexec.SendAnswer{PermissionMode: proto.ModeBypass}, asked: "auto", broken: true},
		{name: "a guest's, held", terms: RuntimeTerms{message: conv, agy: true, sender: RuntimeSender{guest: true}}, said: agentexec.SendAnswer{PermissionMode: proto.ModeDefault}},
		{name: "a router's, not isolated", terms: RuntimeTerms{message: conv, router: true}, broken: true},
		{name: "a router's", terms: RuntimeTerms{message: conv, router: true}, said: agentexec.SendAnswer{RouterIsolated: true}},
	} {
		if bypassed, err := tc.terms.CheckAnswer(tc.said, tc.asked); bypassed != tc.bypassed || (err != nil) != tc.broken {
			t.Errorf("%s: bypassed=%v err=%v", tc.name, bypassed, err)
		}
	}
}

const mainRole = assistantwire.SupervisionRoleMain

// running is the record of a conversation that runs on policy in role, compacted or not.
func running(t interface{ Fatal(...any) }, policy string, role assistantwire.SupervisionRole, compacted bool) record.View {
	_, opening := record.CaptureOpening(false, record.NewOpeningInputs("fixed", policy, role, "style", "prompt"))
	opening = opening.WithSkillList("the skills of then")
	if compacted {
		opening = record.MarkOpeningCompacted(opening, false)
	}
	st, ok := recordtest.New(map[string]recordtest.Row{"conv": {Launcher: "agy", RuntimeAssistant: true, SupervisionInstructions: policy,
		SupervisionRole: role, StyleInstructions: "style", SystemPrompt: "prompt", Opening: opening}}).Get("conv")
	if !ok {
		t.Fatal("no record")
	}
	return st
}

// bringing is the plan of a message that brings policy for role to the conversation of st.
func bringing(ctx context.Context, st record.View, policy string, role assistantwire.SupervisionRole, cwd string) *RuntimeOpeningPlan {
	h := host{agent: "agy"}
	terms := NewRuntimeTerms(h, NewRuntimeMessage("conv", "agy", "", true), RuntimeSender{}, "auto", policy, "new style")
	terms.prompt = "prompt"
	terms.Supervise(role, true, "")
	return NewRuntimeOpeningPlan(ctx, h, terms, st, true, cwd)
}

// A new wording of the policy for the same role waits for a working runtime, and the operator reads that it was the
// wording. Nothing of the opening put off is left to record, or to load tools again for.
func TestAPutOffOpeningLeavesNothingBehind(t *testing.T) {
	ctx, st := sessionassistant.WithSupervision(t.Context()), running(t, "old policy", mainRole, true)
	p := bringing(ctx, st, "new policy", mainRole, t.TempDir())
	if !p.Pending() || !p.MayWait() || !p.DropsTools() || p.PendingOpening() == nil || !p.Rotates(host{agent: "agy"}, st) {
		t.Fatalf("a compacted conversation's new policy is not pending: %+v", p)
	}
	if system := p.System(st); !strings.Contains(system, "new policy") || strings.Contains(system, "old policy") {
		t.Fatalf("system layer = %q", system)
	}

	notice, err := p.BusyDecision(ctx, st)
	if want := DeferredPolicyNotice(true, mainRole, mainRole); err != nil || notice != want {
		t.Errorf("notice = %q, %v, want the revision's: %q", notice, err, want)
	}
	if p.next != nil || p.PendingOpening() != nil || p.DropsTools() || p.Pending() || p.MayWait() || p.Rotates(host{agent: "agy"}, st) {
		t.Errorf("the opening is still brought: %+v", p)
	}
	if next := p.Delivered(st, "tools"); next != nil {
		t.Errorf("the record takes the opening put off: %+v", next)
	}
	if policy := p.Policy(); policy.Policy != "old policy" || policy.Style != "style" || policy.RoleKnown {
		t.Errorf("the policy in force = %+v", policy)
	}
	if opening := p.Opening(st); opening == nil || opening.Revision != st.Opening().Revision() {
		t.Errorf("the runtime is told %+v, want its own revision", opening)
	}
	if notice := p.Defer(st); notice != "" {
		t.Errorf("put off twice: %q", notice)
	}
}

// A supervision delivery for a new role waits for the current work; an ordinary message goes in on the running policy.
func TestANewRoleHoldsOnlySupervision(t *testing.T) {
	st := running(t, "old policy", mainRole, true)
	leader := assistantwire.SupervisionRoleLeader
	ctx := sessionassistant.WithSupervision(t.Context())
	notice, err := bringing(ctx, st, "new policy", leader, "").BusyDecision(ctx, st)
	if codeOf(err) != assistantwire.CodeConversationBusy || !strings.Contains(notice, `("main" to "leader")`) {
		t.Errorf("a supervision delivery: %q, %v", notice, err)
	}
	notice, err = bringing(t.Context(), st, "new policy", leader, "").BusyDecision(t.Context(), st)
	if err != nil || notice != DeferredPolicyNotice(false, mainRole, leader) {
		t.Errorf("an ordinary message: %q, %v", notice, err)
	}
	notice, err = bringing(t.Context(), st, "new policy", mainRole, "").BusyDecision(t.Context(), st)
	if err != nil || notice != DeferredPolicyNotice(true, mainRole, mainRole) {
		t.Errorf("an ordinary message on a new wording: %q, %v", notice, err)
	}
}

func TestStartParamsCarryTheFirstMessage(t *testing.T) {
	h := host{agent: "claude"}
	start := func(ctx context.Context, sender RuntimeSender, req agentexec.SendRequest) map[string]any {
		terms := NewRuntimeTerms(h, NewRuntimeMessage("", "work", "", true), sender, "plan", "policy", "")
		p := NewRuntimeOpeningPlan(ctx, h, terms, record.View{}, false, "/space")
		return p.StartParams(ctx, req, "system", "work")
	}
	ctx := sessionassistant.WithNewID(t.Context(), "reserved")
	params := start(ctx, RuntimeSender{}, agentexec.SendRequest{Model: "m"})
	if params["cwd"] != "/space" || params["model"] != "m" || params["permission_mode"] != "plan" || params["supervision_instructions"] != "system" {
		t.Errorf("the owner's start = %v", params)
	}
	for _, key := range []string{"session_id", "launcher", "enforce_readonly"} {
		if _, ok := params[key]; ok {
			t.Errorf("the owner's start has %s: %v", key, params)
		}
	}
	params = start(nodekit.WithVisitorRuntime(ctx, "dsh"), RuntimeSender{visitor: true}, agentexec.SendRequest{})
	if _, told := params["supervision_instructions"]; params["session_id"] != "reserved" || told {
		t.Errorf("a visitor's start = %v, want it under its reserved id, without the policy", params)
	}
	params = start(ctx, RuntimeSender{}, agentexec.SendRequest{EnforceReadonly: true})
	if params["launcher"] != "work" || params["enforce_readonly"] != true {
		t.Errorf("a read-only start = %v", params)
	}
}

// line is a runtime that answers each message with the next of says, and the gate each further one passes: the
// node's part, which takes the retry from the plan.
type line struct {
	plan    *RuntimeOpeningPlan
	st      record.View
	says    []string
	refuses string // the gate that admits nothing any more
	sent    []agentexec.SendRequest
	passed  []string
	notices []string
}

var answers = map[string]func() (agentexec.SendAnswer, error){
	"delivered": func() (agentexec.SendAnswer, error) {
		return agentexec.SendAnswer{Outcome: agentexec.SendDelivered}, nil
	},
	"queued": func() (agentexec.SendAnswer, error) { return agentexec.SendAnswer{Outcome: agentexec.SendQueued}, nil },
	"busy": func() (agentexec.SendAnswer, error) {
		return agentexec.SendAnswer{}, answered(assistantwire.CodeConversationBusy, "busy", sessionexec.DeliveredNone)
	},
	"busy, maybe in": func() (agentexec.SendAnswer, error) {
		return agentexec.SendAnswer{}, answered(assistantwire.CodeConversationBusy, "busy", sessionexec.DeliveredUnknown)
	},
	"no auto": func() (agentexec.SendAnswer, error) {
		return agentexec.SendAnswer{}, answered("invalid", "auto mode is unavailable", sessionexec.DeliveredNone)
	},
	"no auto, maybe in": func() (agentexec.SendAnswer, error) {
		return agentexec.SendAnswer{}, answered("invalid", "auto mode is unavailable", sessionexec.DeliveredUnknown)
	},
}

func (l *line) Send(_ context.Context, _ agentexec.Binding, r agentexec.SendRequest) (agentexec.SendAnswer, error) {
	l.sent = append(l.sent, r)
	return answers[l.says[len(l.sent)-1]]()
}

func (l *line) pass(gate string) (Route, error) {
	l.passed = append(l.passed, gate)
	if l.refuses == gate {
		return Route{}, errors.New("not admitted")
	}
	return NewRoute(l, time.Minute), nil
}

func (l *line) PutOpeningOff(_ context.Context, r agentexec.SendRequest) (agentexec.SendRequest, Route, error) {
	r, notice := l.plan.Retry(r, l.st)
	l.notices = append(l.notices, notice)
	route, err := l.pass("opening")
	return r, route, err
}

func (l *line) DropAutoMode(context.Context) (Route, bool, error) {
	route, err := l.pass("mode")
	return route, err == nil, err
}

// Whatever the runtime answers: a message goes again only after one the runtime certainly did not take, once per
// reason, each time admitted anew. What the record takes is what the last message carried. One that is queued is no work.
func TestRuntimeDeliveryRapid(t *testing.T) {
	cwd := t.TempDir()
	kinds := []string{"delivered", "queued", "busy", "busy, maybe in", "no auto", "no auto, maybe in"}
	rapid.Check(t, func(rt *rapid.T) {
		st := running(rt, "old policy", mainRole, rapid.Bool().Draw(rt, "compacted"))
		plan := bringing(t.Context(), st, rapid.SampledFrom([]string{"old policy", "new policy"}).Draw(rt, "policy"), mainRole, cwd)
		pending, brought := plan.MayWait(), plan.PendingOpening()
		dropsAuto := rapid.Bool().Draw(rt, "may drop auto")
		l := &line{plan: plan, st: st, refuses: rapid.SampledFrom([]string{"", "opening", "mode"}).Draw(rt, "refuses"),
			says: rapid.SliceOfN(rapid.SampledFrom(kinds), 3, 3).Draw(rt, "says")}

		// The model: what goes, and through which gate.
		var gates []string
		last := l.says[0]
		admitted := func(gate string) bool { gates = append(gates, gate); return l.refuses != gate }
		if last == "busy" && pending {
			if last = "refused"; admitted("opening") {
				last = l.says[1]
			}
		}
		if last == "no auto" && dropsAuto {
			if last = "refused"; admitted("mode") {
				last = l.says[len(gates)]
			}
		}

		var o Owner
		target := boundTarget(t, &o, "conv")
		target.ThroughRuntime(l, NewRoute(l, time.Minute), true, "agy", plan.MayWait(), dropsAuto)
		req := agentexec.SendRequest{Mode: "auto", Opening: plan.Opening(st)}
		plan.Fill(&req, plan.System(st), "context", nil)
		said, err := target.Send(t.Context(), target.Binding(), req)

		wentIn := last == "delivered" || last == "queued"
		if !slices.Equal(l.passed, gates) || (err == nil) != wentIn {
			rt.Fatalf("%v: passed %v, err %v, want %v, in %v", l.says, l.passed, err, gates, wentIn)
		}
		wantSent := 1 + len(gates)
		if last == "refused" {
			wantSent--
		}
		if len(l.sent) != wantSent {
			rt.Fatalf("%v: sent %d times, want %d", l.says, len(l.sent), wantSent)
		}

		out, putOff := l.sent[len(l.sent)-1], slices.Contains(gates, "opening")
		if last != "refused" && *out.Supervision != plan.System(st) {
			rt.Fatalf("%v: the message carried %q, the plan holds %q", l.says, *out.Supervision, plan.System(st))
		}
		if putOff != (plan.Policy().Style == "style" && !plan.Policy().RoleKnown) {
			rt.Fatalf("%v: put off %v, policy %+v", l.says, putOff, plan.Policy())
		}
		if next := plan.Delivered(st, ""); putOff && next != nil || !putOff && !st.Opening().Equal(brought) && next != brought {
			rt.Fatalf("%v: put off %v, the record takes %+v", l.says, putOff, next)
		}
		if slices.Contains(gates, "mode") && last != "refused" && out.Mode != proto.ModeBypass {
			rt.Fatalf("%v: went again in mode %q", l.says, out.Mode)
		}
		compaction, first, listed := rapid.Bool().Draw(rt, "compaction"), rapid.Bool().Draw(rt, "first"), rapid.Bool().Draw(rt, "listed")
		if wentIn && RuntimeStartsWork(said, compaction, first, listed) != (last == "delivered" && !compaction && (first || listed)) {
			rt.Fatalf("%v: works on a message that was %s", l.says, last)
		}
	})
}

func TestRuntimeInputTextSwarmPromotionAndRestriction(t *testing.T) {
	const raw = " \t/swarm split work across workers\nkeep body"
	if got, cmd := RuntimeInputText(agentprompt.Antigravity, raw, 0, false, false); got != "/swarm split work across workers\nkeep body" || cmd {
		t.Fatalf("ordinary agy swarm: got=%q cmd=%v", got, cmd)
	}
	if got, cmd := RuntimeInputText(agentprompt.Antigravity, raw, 0, false, true); got != raw || cmd {
		t.Fatalf("restricted agy swarm promoted or dropped context: got=%q cmd=%v", got, cmd)
	}
	if got, cmd := RuntimeInputText(agentprompt.Antigravity, "/swarm single line", 0, false, true); got != "/swarm single line" || cmd {
		t.Fatalf("restricted agy single-line swarm dropped context: got=%q cmd=%v", got, cmd)
	}
	if got, cmd := RuntimeInputText("claude", raw, 0, false, false); got != raw || cmd {
		t.Fatalf("non-agy swarm unexpectedly mutated: got=%q cmd=%v", got, cmd)
	}
}
