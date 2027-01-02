package assistant

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/telemetry"
)

// AgyInputScope describes the conversation before looking up its live owner.
type AgyInputScope struct {
	local, noOwnerData, public, router, inbox, readOnly, first bool
}

func NewAgyInputScope(local, noOwnerData, public, router, inbox, readOnly, first bool) AgyInputScope {
	return AgyInputScope{local, noOwnerData, public, router, inbox, readOnly, first}
}

// CanDefer checks the submission before consulting the runtime registry. Only
// the current owner of an idle conversation can yield an ordinary follow-up.
func (s AgyInputScope) CanDefer(ctx context.Context, text string, images, skills int, owns, turnActive func() bool) bool {
	return s.local && !s.noOwnerData && !s.public && !s.router && !s.inbox && !s.readOnly && !s.first &&
		!sessionassistant.Interjects(ctx) && skills == 0 && !nodekit.RuntimeCommandOnly(text, images) &&
		owns() && !turnActive()
}

// DeferColdAgyInput allows the manager to keep a direct device submission before
// ACP starts. A kept delivery retains the hub time and ID but lacks owner_input,
// so it can proceed even if the companion still reports an unloaded session.
func DeferColdAgyInput(ctx context.Context, direct, recoverable bool, row proto.Session, acpActive map[string]bool) bool {
	active, reported := acpActive[row.SessionID]
	return direct && recoverable && ctx.Err() == nil && runtimeextras.ClientMsgIDFrom(ctx) != "" &&
		!runtimeextras.HasAgyMigrateAuthMode(ctx) && reported && !active && agy.RowSafeIdle(row) &&
		!row.AwaitingFirstMessage && !row.BlocksSteer() && (row.Capabilities == nil || row.Capabilities.Send)
}

// RuntimeInputText returns the text and whether to send it without the context
// block. Bare commands need byte zero, except the first input needs instructions.
// Antigravity workflows always keep context and can move to byte zero only on
// trusted conversations outside the inbox.
func RuntimeInputText(agent, text string, images int, first, restricted bool) (string, bool) {
	if agent == agentprompt.Antigravity {
		if ordered, ok := agentprompt.WorkflowCommand(text); ok {
			if !restricted {
				text = ordered
			}
			return text, false
		}
	}
	return text, !first && nodekit.RuntimeCommandOnly(text, images)
}

// RuntimeHost is what the runtime a message goes to says about itself.
type RuntimeHost interface {
	Agent() string
	RemoteAgent() bool
	RouterIsolation() bool
	SupervisionPolicy() bool
	SupervisionPolicyRotates() bool
	OpeningRecord() bool
	CanPreparePiVisitor(launcher string) bool
}

// RuntimeMessage is one message for a runtime. Without an id it opens its conversation, and without input it only
// prepares it.
type RuntimeMessage struct {
	id, launcher, origin string
	hasInput             bool
}

func NewRuntimeMessage(id, launcher, origin string, hasInput bool) RuntimeMessage {
	return RuntimeMessage{id: id, launcher: launcher, origin: origin, hasInput: hasInput}
}

// RuntimeRoute is where a message goes: the runtime of its launcher, if one is connected, and whether its conversation
// is on a runtime.
type RuntimeRoute struct {
	id, launcher         string
	connected, agy, runs bool
}

// NewRuntimeRoute: connected and agy say of the launcher's runtime that there is one and that it runs Antigravity, runs
// of conversation id that a runtime runs it.
func NewRuntimeRoute(id, launcher string, connected, agy, runs bool) RuntimeRoute {
	return RuntimeRoute{id: id, launcher: launcher, connected: connected, agy: agy, runs: runs}
}

// ErrRouteAway: the message needs its runtime connected, and it is not.
var ErrRouteAway = errors.New("the runtime is not connected")

// Admit refuses what no runtime, or not this one, gives a message: a service tier, a configuration directory of the
// owner's, orchestrator settings, and a conversation another kind of agent runs.
func (r RuntimeRoute) Admit(ctx context.Context, e modelswitch.Execution, tier string, guest bool) error {
	if tier != "" {
		return ServiceTierRefusal(ctx, "assistant_service_tier_unsupported")
	}
	if e.ConfigDir != "" && !guest {
		return errors.New(assistantwire.ConfigDirClaudeOnly)
	}
	if !e.Orchestrator.Empty() {
		if !r.connected {
			return ErrRouteAway
		}
		if !r.agy {
			return sessionexec.Refusal("unsupported", "orchestrator settings require an Antigravity runtime", nil)
		}
	}
	if r.id != "" && (!r.connected || !r.runs) && !(r.runs && r.launcher == "") {
		return AgentSwitchNewConversationRefusal(ctx)
	}
	return nil
}

// RuntimeInboxMode is the permission mode an Inbox message has on a runtime, for one asked for in mode. attests: the
// runtime attests the origin. External runtimes and older companions do not, before they load tools and MCP servers:
// they are refused rather than left an unguarded startup window.
func RuntimeInboxMode(ctx context.Context, mode string, attests bool) (string, error) {
	if !attests {
		return "", sessionexec.Refusal(proto.CodeLauncherIncompatible, i18n.T(i18n.From(ctx), "rpc-errors.inbox_launcher_unsupported"),
			map[string]any{"retryable": false, "reason": "inbox_launcher_unsupported"})
	}
	if mode == "auto" || mode == proto.ModePlan {
		mode = proto.ModeDefault
	}
	return mode, nil
}

// RuntimeSender is whom a runtime's conversation speaks with: the owner, a guest held to its tools, or a visitor.
type RuntimeSender struct {
	guest, room, visitor bool
	isolated             bool // a visitor the runtime keeps apart, as it does a guest
	kind                 string
	tools                []string
}

// NewRuntimeSender reads the sender from the start ctx carries and from what the records and cwd say of conversation id.
// visitor: the records have it as a visitor's.
func NewRuntimeSender(ctx context.Context, sessions assistantguest.Sessions, paths assistantguest.Paths, id, cwd string, visitor bool) RuntimeSender {
	given := nodekit.GuestToolsFrom(ctx)
	s := RuntimeSender{tools: runtimereg.CanonicalTools(given), kind: strings.TrimSpace(nodekit.GuestKindFrom(ctx))}
	guest, room, kind, tools, _ := sessions.Resolve(id, cwd)
	s.room = room || s.kind == "" && paths.Room(cwd)
	if len(s.tools) == 0 && len(tools) > 0 {
		s.tools = tools
	}
	if s.kind == "" {
		if kind != "" {
			s.kind = kind
		} else if s.room {
			s.kind = sessionassistant.GuestMeeting
		}
	}
	// An empty list of tools is a guest's too: one that has none.
	s.guest = given != nil || len(s.tools) > 0 || s.kind != "" || s.room || guest
	s.visitor = !s.guest && (visitor || nodekit.VisitorFrom(ctx))
	return s
}

func (s RuntimeSender) Guest() bool     { return s.guest }
func (s RuntimeSender) Visitor() bool   { return s.visitor }
func (s RuntimeSender) Isolated() bool  { return s.isolated }
func (s RuntimeSender) Kind() string    { return s.kind }
func (s RuntimeSender) Tools() []string { return s.tools }

// Foreign: the conversation is not the owner's, and gets none of the owner's data.
func (s RuntimeSender) Foreign() bool { return s.guest || s.visitor }

// Scoped: the runtime holds the conversation to the sender's tools.
func (s RuntimeSender) Scoped() bool { return s.guest || s.isolated }

// AdmitVisitor refuses a visitor h cannot take. apart: h keeps a guest's and a visitor's conversations apart; recorded:
// the node has records to keep a prepared conversation in.
func (s *RuntimeSender) AdmitVisitor(ctx context.Context, h RuntimeHost, m RuntimeMessage, apart, recorded bool) error {
	pi := m.launcher == "pi-web" || h.Agent() == light.AgentPi
	if s.visitor && m.id == "" && pi &&
		(!h.CanPreparePiVisitor(m.launcher) || m.hasInput || !recorded || sessionassistant.NewIDFrom(ctx) == "") {
		return nodekit.ErrVisitorMismatch
	}
	s.isolated = s.visitor && apart
	return nodekit.VisitorRefused(ctx, s.visitor, s.isolated, h.Agent() == agentprompt.Antigravity, m.id != "" || pi)
}

// OpensWorkspace: m may open a split workspace's conversation, or carry on one: the owner's, outside the Inbox.
func (s RuntimeSender) OpensWorkspace(m RuntimeMessage) bool {
	return !s.Foreign() && m.origin != modelswitch.OriginInbox && (m.id == "") != m.hasInput
}

// AdmitGuest checks a guest's tools for a conversation in cwd. apart is AdmitVisitor's.
func (s *RuntimeSender) AdmitGuest(paths assistantguest.Paths, cwd string, apart bool) error {
	if !s.guest {
		return nil
	}
	if !apart {
		return assistantguest.ErrAgent
	}
	if err := paths.ValidateRuntimePolicy(s.room, s.kind, s.tools, cwd); err != nil {
		return err
	}
	s.kind = sessionassistant.GuestRuntimeKind(s.kind)
	return nil
}

// HoldVisitor holds an isolated visitor to tools.
func (s *RuntimeSender) HoldVisitor(tools []string) {
	s.kind, s.tools = sessionassistant.GuestVisitor, tools
}

// RuntimeTerms is what a runtime runs a message under: its sender and origin, the permission mode, and the
// supervision its opening starts from (RuntimeOpeningPlan).
type RuntimeTerms struct {
	message       RuntimeMessage
	sender        RuntimeSender
	agy           bool
	supervised    bool // the runtime takes the policy as a field of its own
	router, main  bool
	mode          string
	policy, style string
	prompt        string
	role          assistantwire.SupervisionRole
	roleKnown     bool
}

func NewRuntimeTerms(h RuntimeHost, m RuntimeMessage, s RuntimeSender, mode, policy, style string) RuntimeTerms {
	t := RuntimeTerms{message: m, sender: s, agy: h.Agent() == agentprompt.Antigravity, supervised: h.SupervisionPolicy(),
		mode: mode, policy: policy, style: style}
	if s.Foreign() {
		t.mode, t.policy, t.style = proto.ModeDefault, "", ""
	}
	return t
}

func (t RuntimeTerms) Mode() string { return t.mode }
func (t RuntimeTerms) Router() bool { return t.router }
func (t RuntimeTerms) Main() bool   { return t.main }

// Inbox: the message is the Inbox's. A guest's or a visitor's never is.
func (t RuntimeTerms) Inbox() bool {
	return t.message.origin == modelswitch.OriginInbox && !t.sender.Foreign()
}

// AdmitInbox gives an Inbox message its mode. attests is RuntimeInboxMode's.
func (t *RuntimeTerms) AdmitInbox(ctx context.Context, attests bool) (err error) {
	if t.Inbox() {
		t.mode, err = RuntimeInboxMode(ctx, t.mode, attests)
	}
	return err
}

// LosePolicy takes the policy out for a runtime that has no field for it. lost: there was more to it than the code mode
// guidance, which the node says, or refuses the message for.
func (t *RuntimeTerms) LosePolicy() (lost bool) {
	if t.supervised || t.policy == "" {
		return false
	}
	base, _ := prompts.SplitCodeModeGuidance(t.policy)
	t.policy = ""
	return base != ""
}

// Settle settles the mode, the system prompt and whether this is the main or a router's conversation, by its record st
// and e, what the manager asked for. explicit: the sender chose the mode; readonly: the conversation must not write.
func (t *RuntimeTerms) Settle(ctx context.Context, h RuntimeHost, st record.View, e modelswitch.Execution, explicit, readonly bool) error {
	t.router = !t.sender.Foreign() && (e.IsRouter() || st.SessionProfile() == string(assistantwire.SessionProfileRouter))
	if t.router {
		if !h.RouterIsolation() {
			return sessionexec.Refusal(assistantwire.CodeRouterRuntimeUnsupported, "this runtime does not support isolated router sessions", nil)
		}
		mode, err := modelswitch.ResolveRouterMode(true, t.mode, explicit)
		if err != nil {
			return sessionexec.Refusal(assistantwire.CodeRouterPermissionUnsupported, err.Error(), nil)
		}
		t.mode = mode
	}
	if readonly {
		t.mode = proto.ModeDefault
	}
	var unsupported bool
	if t.prompt, unsupported = modelswitch.ResolveRuntimeSystemPrompt(t.supervised, t.sender.Foreign(), e.SystemPrompt, st.SystemPrompt()); unsupported {
		return sessionexec.Refusal(assistantwire.CodeSystemPromptRuntime, "this runtime does not support custom router system_prompt", nil)
	}
	main, known := ctx.Value(RuntimeMainConversationKey{}).(bool)
	if !known {
		main = st.IsMain()
	}
	t.main = main && !t.sender.Foreign() && t.message.origin != modelswitch.OriginInbox
	if !t.supervised {
		t.style = ""
	}
	return nil
}

// Supervise gives the conversation its task follow-up role, known when the manager said one, and the main conversation
// on Antigravity the policy prepared for its directory.
func (t *RuntimeTerms) Supervise(role assistantwire.SupervisionRole, known bool, prepared string) {
	t.role, t.roleKnown = role, known
	t.policy = runtimeextras.RuntimeMainPolicy(t.main && t.agy && t.supervised, prepared, role, t.policy)
}

// ChangesOrigin: the message takes its conversation to or from the Inbox's tools. known: st is its record.
func (t RuntimeTerms) ChangesOrigin(st record.View, known bool) bool {
	if t.sender.Foreign() || t.message.id == "" {
		return false
	}
	if !known {
		return t.message.origin == modelswitch.OriginInbox
	}
	return modelswitch.AssistantOriginToolPolicy(st.Origin()) != modelswitch.AssistantOriginToolPolicy(t.message.origin)
}

// AdmitOriginChange refuses a change of origin while the worker, which starts again for it, has status, and without input
// to start it with.
func (t RuntimeTerms) AdmitOriginChange(status string) error {
	if status == proto.StatusWorking || status == proto.StatusBlocked {
		return ErrOriginBusy
	}
	if !t.message.hasInput {
		return errors.New("changing runtime assistant origin requires input to restart the worker")
	}
	return nil
}

// Request is the send the message starts from.
func (t RuntimeTerms) Request() agentexec.SendRequest {
	req := agentexec.SendRequest{Assistant: true}
	if t.router {
		req.Profile, req.BuiltinTools = string(assistantwire.SessionProfileRouter), []string{}
	}
	return req
}

// DropsAuto: the conversation may go on without the automatic mode.
func (t RuntimeTerms) DropsAuto() bool {
	return t.message.origin != modelswitch.OriginInbox && !t.sender.Foreign() && !t.router
}

// CheckAnswer judges what the runtime said to a message sent in mode asked. An error means that it broke out of what the
// conversation is held to; bypassed, that it runs the turn without the automatic mode.
func (t RuntimeTerms) CheckAnswer(said agentexec.SendAnswer, asked string) (bypassed bool, err error) {
	switch {
	case t.router:
		return false, nodekit.CheckRouterSendResponse(said.PermissionMode, said.RouterIsolated)
	case t.sender.Scoped():
		if said.PermissionMode != "" && said.PermissionMode != proto.ModeDefault {
			return false, errors.New("guest runtime session escalated permission mode")
		}
		return false, nil
	}
	return t.DropsAuto() && t.agy && asked == "auto" && said.PermissionMode == proto.ModeBypass, nil
}

// InterjectedContext is context with the note that the message joins the turn that runs.
func InterjectedContext(context string) string {
	note := "<persona-context>\n" + strings.TrimSpace(prompts.RenderInterject(prompts.Interject{Background: false})) + "\n</persona-context>"
	if context != "" {
		note = strings.TrimSpace(context + "\n\n" + note)
	}
	return note
}

// RuntimeStartsWork: the runtime works on the message now. Not on one that it queued, nor on a compaction. first: the
// conversation had none before; listed: the runtime lists it.
func RuntimeStartsWork(said agentexec.SendAnswer, compaction, first, listed bool) bool {
	return !compaction && !said.Queued() && (first || listed)
}

// Route is the way to a runtime as its connection has it now, and how long one message may take on it.
type Route struct {
	driver  agentexec.Sender
	timeout time.Duration
}

func NewRoute(driver agentexec.Sender, timeout time.Duration) Route {
	return Route{driver: driver, timeout: timeout}
}

func (r Route) send(ctx context.Context, b agentexec.Binding, req agentexec.SendRequest) (said agentexec.SendAnswer, err error) {
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	err = telemetry.NodeSendOf(ctx).Runtime(func() (map[string]float64, error) {
		var err error
		said, err = r.driver.Send(ctx, b, req)
		return said.Timing, err
	})
	return said, err
}

// RuntimeEffects is what the node changes before a message goes to a runtime another time. An error means it does not go.
type RuntimeEffects interface {
	// PutOpeningOff has the runtime go on with the opening it runs on, which was busy with it, and gives the message as it
	// goes in then.
	PutOpeningOff(ctx context.Context, req agentexec.SendRequest) (agentexec.SendRequest, Route, error)
	// DropAutoMode has the conversation ask for nothing, on a runtime that has no automatic mode. granted is false when
	// the runtime is not one it may do that on: nothing changed.
	DropAutoMode(ctx context.Context) (route Route, granted bool, err error)
}

// runtimeCarrier is a conversation an agent runtime runs.
type runtimeCarrier struct {
	effects  RuntimeEffects
	route    Route
	agy      bool
	launcher string
	opening  bool // the message brings a new opening, which may wait until the runtime is idle
	dropAuto bool // the conversation may go on without the automatic mode
}

// ThroughRuntime has the request's message go over route. opening: it brings a new opening, which may be put off;
// dropAuto: the conversation may do without the automatic mode.
func (t *Target) ThroughRuntime(effects RuntimeEffects, route Route, agy bool, launcher string, opening, dropAuto bool) {
	t.in.carrier = runtimeCarrier{effects: effects, route: route, agy: agy, launcher: launcher, opening: opening, dropAuto: dropAuto}
}

// send puts the message to the runtime, and again only where the runtime said that it did not take it: once without the
// new opening, when it was busy, and once without the automatic mode, when it has none. Each is allowed anew first.
func (c runtimeCarrier) send(ctx context.Context, t Target, r agentexec.SendRequest) (agentexec.SendAnswer, error) {
	b, effects := agentexec.SessionBinding(string(t.Binding().SessionID)), c.effects
	said, err := c.route.send(ctx, b, r)
	if err != nil && c.opening && runtimeextras.RPCCode(err) == assistantwire.CodeConversationBusy &&
		sessionexec.ConfirmedNotDelivered(runtimeextras.NormalizeAgyPreExecError(c.agy, err, cmp.Or(c.launcher, "agy"))) {
		var route Route
		if r, route, err = effects.PutOpeningOff(ctx, r); err != nil {
			return agentexec.SendAnswer{}, err
		}
		said, err = route.send(ctx, b, r)
	}
	if err != nil && c.dropAuto && r.Mode == "auto" && autoModeRefused(err) {
		route, granted, refused := effects.DropAutoMode(ctx)
		if refused != nil {
			return agentexec.SendAnswer{}, refused
		}
		if granted {
			r.Mode = proto.ModeBypass
			said, err = route.send(ctx, b, r)
		}
	}
	return said, err
}

// autoModeRefused: the runtime took nothing of the message because it has no automatic mode. Words alone do not say so
// when the error itself says that the message may have arrived.
func autoModeRefused(err error) bool {
	var coded *rpc.Error
	if errors.As(err, &coded) {
		if evidence := sessionexec.DeliveredOf(coded); evidence != "" && evidence != sessionexec.DeliveredNone {
			return false
		}
	}
	return runtimeextras.IsAgyAutoModeUnavailableErr(err)
}
