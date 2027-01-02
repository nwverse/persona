package assistant

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// SharedAssistantStub is the short constant text written to shared CLAUDE.md and AGENTS.md in
// Persona-managed assistant and space directories. It never varies with devices, connectors,
// phone tools, extensions, or hub prompt revisions, so preparing a directory for one
// conversation cannot invalidate another conversation's KV cache.
const SharedAssistantStub = "# Persona Assistant\n\nFollow the session instructions delivered by Persona for this conversation.\n"

// PreparedClaudeInstructionsFile and PreparedAgentsInstructionsFile store a directory's latest
// rendered instructions for newly created conversations and post-compaction refreshes. They are
// dot-prefixed so Claude Code, Codex, and Antigravity do not auto-load them from disk.
const (
	PreparedClaudeInstructionsFile = ".persona-assistant-prepared-claude.md"
	PreparedAgentsInstructionsFile = ".persona-assistant-prepared-agents.md"
)

// JoinOpeningSystemLayer joins the opening components in canonical order without trimming source whitespace.
func JoinOpeningSystemLayer(fixed, supervision, style, systemPrompt, skillList string) string {
	return JoinInstructionRemainderAndPolicy(
		JoinInstructionRemainderAndPolicy(
			JoinInstructionRemainderAndPolicy(
				JoinInstructionRemainderAndPolicy(fixed, supervision),
				style,
			),
			systemPrompt,
		),
		skillList,
	)
}

// WritePreparedInstructions atomically stores the directory's latest rendered instructions for new
// conversations and post-compaction refreshes.
func WritePreparedInstructions(cwd, claude, nonClaude string) error {
	if nonClaude == "" {
		nonClaude = claude
	}
	if err := WriteIfChanged(filepath.Join(cwd, PreparedClaudeInstructionsFile), []byte(claude)); err != nil {
		return err
	}
	return WriteIfChanged(filepath.Join(cwd, PreparedAgentsInstructionsFile), []byte(nonClaude))
}

// ReadPreparedInstructions reads the directory's latest prepared instructions from disk.
// ok is false when the directory has no prepared instruction file (for example a user repo or
// an older unprepared directory).
func ReadPreparedInstructions(cwd string, nonClaude bool) (string, bool) {
	if cwd == "" {
		return "", false
	}
	name := PreparedClaudeInstructionsFile
	if nonClaude {
		name = PreparedAgentsInstructionsFile
	}
	b, err := os.ReadFile(filepath.Join(cwd, name))
	if err != nil {
		return "", false
	}
	return string(b), true
}

// ResolveExecutionOpening captures a new record.OpeningRecord on creation (!resume) or resolves the
// stored record on an existing conversation (resume).
func ResolveExecutionOpening(resume bool, stored *record.OpeningRecord, isolated bool, current record.OpeningInputs) (record.OpeningInputs, *record.OpeningRecord, bool) {
	if !resume {
		eff, rec := record.CaptureOpening(isolated, current)
		return eff, rec, rec != nil
	}
	return record.ResolveOpening(stored, isolated, current)
}

type openingReferences func(cwd string) (direct bool, guided, supervision string)

// ResolveLocalOpening applies the opening a native process receives. A frozen record
// needs neither a prepared file read nor a lookup of the directory's current policy.
func ResolveLocalOpening(e *modelswitch.Execution, cwd string, nonClaude, resume, isolated bool, stored *record.OpeningRecord, refs openingReferences) *record.OpeningRecord {
	var current record.OpeningInputs
	if !isolated && (!resume || !stored.Frozen()) {
		fixed, _ := ReadPreparedInstructions(cwd, nonClaude)
		sup := e.SupervisionInstructions
		if e.IsMain && e.Origin != modelswitch.OriginInbox && e.External == nil {
			if direct, guided, _ := refs(cwd); !direct {
				sup = nodekit.GuidedMainPolicy(cwd, guided, e.SupervisionRole, sup)
			}
		}
		current = record.NewOpeningInputs(fixed, sup, e.SupervisionRole, e.StyleInstructions, e.SystemPrompt)
	}
	eff, next, frozen := ResolveExecutionOpening(resume, stored, isolated, current)
	e.FixedInstructions, e.SupervisionInstructions, e.SupervisionRole, e.StyleInstructions, e.SystemPrompt = eff.Parts()
	e.OpeningFrozen = frozen
	return next
}

// ResolveWarmOpening completes the manager's decision from the session, never the retained request.
// Only a real send can adopt the next opening after compaction.
func ResolveWarmOpening(e *modelswitch.Execution, st record.View, runtime, supportsPolicy bool, refs openingReferences) bool {
	opening := st.Opening()
	if st.Guest() != nil || st.GuestKind() != "" || st.GuestRoomID() != "" || opening.NeedsRefresh() {
		return false
	}
	if opening.Frozen() || !runtime {
		// Native proxies use the Claude file. Frozen records are runtime-independent
		// and authoritative even if an older manager omits style or system prompt.
		ResolveLocalOpening(e, st.Cwd(), false, true, false, opening, refs)
		if e.OpeningFrozen {
			e.StyleResolved, e.SystemPromptResolved = true, true
		}
		return true
	}
	// The only runtime proxy is the opt-in Cloud Code worker. Legacy sessions
	// follow its current policy and AGENTS instructions, as on a runtime send.
	prompt, unsupported := modelswitch.ResolveRuntimeSystemPrompt(supportsPolicy, false, e.SystemPrompt, st.SystemPrompt())
	if unsupported {
		return false
	}
	if !supportsPolicy {
		e.SupervisionInstructions, e.StyleInstructions = "", ""
	}
	_, guided, supervision := refs(st.Cwd())
	policy := runtimeextras.RuntimeMainPolicy(e.IsMain && e.Origin != modelswitch.OriginInbox && supportsPolicy,
		cmp.Or(supervision, guided), e.SupervisionRole, e.SupervisionInstructions)
	e.FixedInstructions, e.SupervisionInstructions, _, _, e.StyleInstructions, e.SystemPrompt, _, _, _ = ResolveRuntimeOpening(
		false, nil, false, st.Cwd(), true, policy, e.SupervisionRole, e.SupervisionRoleResolved, e.StyleInstructions, prompt, st.SupervisionInstructions())
	return true
}

// RuntimeContextFixed returns the fixed-instruction block that runtimes without caps.supervision_policy
// carry via turn context. Runtimes with caps.supervision_policy already deliver fixed instructions
// out of band and receive "". When effectiveFixed is empty and no prepared file exists in cwd, it
// preserves the legacy AssistantInstructionRemainder fallback.
func RuntimeContextFixed(supportsPolicy, isolated bool, effectiveFixed, cwd string, nonClaude bool) (string, error) {
	if supportsPolicy || isolated {
		return "", nil
	}
	if effectiveFixed != "" {
		return effectiveFixed, nil
	}
	if _, hasPrepared := ReadPreparedInstructions(cwd, nonClaude); hasPrepared {
		return "", nil
	}
	return AssistantInstructionRemainder(cwd, nonClaude)
}

// CodexFallbackRemainder returns the legacy split remainder for an unprepared Codex directory.
// When fixed is non-empty or cwd already holds prepared instructions, it returns "".
func CodexFallbackRemainder(fixed, cwd string) (string, error) {
	if fixed != "" {
		return "", nil
	}
	if _, hasPrepared := ReadPreparedInstructions(cwd, true); hasPrepared {
		return "", nil
	}
	return AssistantInstructionRemainder(cwd, true)
}

// ApplyColdCompactOpening populates an execution's opening fields for a cold compaction spawn.
// Frozen records keep their exact bytes until compaction completes; legacy or already-compacted
// sessions use current inputs (excluding isolated guests and visitors).
func ApplyColdCompactOpening(stored *record.OpeningRecord, isolated bool, cwd string, nonClaude bool,
	curSupResolved bool, curSup string, curRoleResolved bool, curRole assistantwire.SupervisionRole,
	curStyleResolved bool, curStyle string,
	fixedOut, supOut *string, roleOut *assistantwire.SupervisionRole, styleOut, sysOut *string, frozenOut *bool) {
	if stored.Frozen() {
		*fixedOut, *supOut, *roleOut, *styleOut, *sysOut = stored.Inputs().Parts()
		*frozenOut = true
		return
	}
	if !isolated {
		if fixed, ok := ReadPreparedInstructions(cwd, nonClaude); ok {
			*fixedOut = fixed
		}
	}
	if curSupResolved {
		*supOut = curSup
	}
	if curRoleResolved {
		*roleOut = curRole
	}
	if curStyleResolved {
		*styleOut = curStyle
	}
	if isolated {
		*fixedOut, *styleOut = "", ""
	}
}

// ResolveRuntimeOpening resolves the effective opening fields and previous policy baseline for
// a runtime session start or send.
func ResolveRuntimeOpening(startedNew bool, stored *record.OpeningRecord, isolated bool, cwd string, nonClaude bool,
	resolvedPolicy string, role assistantwire.SupervisionRole, roleKnown bool, style, customPrompt, fallbackPrevPolicy string) (
	effFixed, effPolicy string, effRole assistantwire.SupervisionRole, effRoleKnown bool,
	effStyle, effCustom, prevFixed, prevPolicy string, next *record.OpeningRecord) {
	var curFixed string
	if !isolated {
		curFixed, _ = ReadPreparedInstructions(cwd, nonClaude)
	}
	eff, next, _ := ResolveExecutionOpening(!startedNew, stored, isolated, record.NewOpeningInputs(
		curFixed, resolvedPolicy, role, style, customPrompt,
	))
	effFixed, effPolicy, effRole, effStyle, effCustom = eff.Parts()
	effRoleKnown = roleKnown
	if effRole != assistantwire.SupervisionRoleNone {
		effRoleKnown = true
	} else {
		effRole = role
	}
	prevPolicy = fallbackPrevPolicy
	prevFixed, storedPolicy, _, _, _ := stored.Inputs().Parts()
	if stored.Revision() > 0 {
		prevPolicy = storedPolicy
	}
	return effFixed, effPolicy, effRole, effRoleKnown, effStyle, effCustom, prevFixed, prevPolicy, next
}

// RuntimeOpeningPlan is the opening a runtime's message goes in on: the one it brings, or, put off while the runtime
// works, the one the runtime runs on. The request, its retry and the record all take it from here.
type RuntimeOpeningPlan struct {
	terms     RuntimeTerms // with the policy, style, prompt and role in force
	cwd       string
	nonClaude bool
	tells     bool // the runtime keeps the opening's revision
	lists     bool // its opening names the skills
	carried   bool // the runtime has the conversation, and takes the policy with each message
	fixed     string
	next      *record.OpeningRecord // nil when the message brings none

	runningFixed, runningPolicy string

	refreshed  bool // next follows a compaction
	revision   bool // only the wording of the policy changed
	pending    bool // the message brings what the runtime does not run on
	deferrable bool // which may wait until the runtime is idle
}

// NewRuntimeOpeningPlan resolves the opening of a message under terms. known: st is the record of its conversation.
func NewRuntimeOpeningPlan(ctx context.Context, h RuntimeHost, terms RuntimeTerms, st record.View, known bool, cwd string) *RuntimeOpeningPlan {
	foreign, opens, inbox := terms.sender.Foreign(), terms.message.id == "", terms.message.origin == modelswitch.OriginInbox
	p := &RuntimeOpeningPlan{
		terms: terms, cwd: cwd, nonClaude: h.Agent() != "claude",
		tells:   !foreign && !inbox && h.OpeningRecord(),
		carried: terms.supervised && !foreign && !opens && known,
	}
	t := &p.terms
	p.fixed, t.policy, t.role, t.roleKnown, t.style, t.prompt, p.runningFixed, p.runningPolicy, p.next = ResolveRuntimeOpening(
		opens, st.Opening(), foreign, cwd, p.nonClaude, t.policy, t.role, t.roleKnown, t.style, t.prompt, st.SupervisionInstructions())
	p.refreshed = p.next.Refreshes(st.Opening())
	p.lists = (opens || p.refreshed) && t.agy && !h.RemoteAgent() && !inbox && h.OpeningRecord() // a remote agent cannot read local skill files
	p.pending = p.carried && (p.refreshed || p.runningFixed != p.fixed || p.runningPolicy != t.policy ||
		st.StyleInstructions() != t.style || st.SystemPrompt() != t.prompt)
	p.revision = t.roleKnown && prompts.SameRolePolicyRevision(p.runningPolicy, t.policy, st.SupervisionRole(), t.role)
	// An ordinary message goes in on the policy the runtime runs, also after the role changed; a supervision delivery for
	// a new role waits for the current work.
	ordinary := t.roleKnown && !sessionassistant.IsSupervision(ctx)
	p.deferrable = p.runningPolicy == t.policy || p.revision || ordinary ||
		(t.roleKnown && t.policy != "" && FirstRegistrationBaseline(st.SupervisionRole(), p.runningPolicy))
	return p
}

// ListSkills has a new opening name the skills the directory offers now.
func (p *RuntimeOpeningPlan) ListSkills(logf func(string, ...any)) {
	if p.lists {
		p.next = WithRuntimeSkills(p.next, p.cwd, logf)
	}
}

// Pending: the message brings an opening the runtime does not run on.
func (p *RuntimeOpeningPlan) Pending() bool { return p.pending }

// MayWait: the message may go in without the opening it brings.
func (p *RuntimeOpeningPlan) MayWait() bool { return p.pending && p.deferrable }

// BusyDecision has a pending opening wait for a working runtime, or refuses the message when it may not. notice is the
// operator's log line, "" for none.
func (p *RuntimeOpeningPlan) BusyDecision(ctx context.Context, st record.View) (notice string, err error) {
	if !p.deferrable {
		return fmt.Sprintf("refused a message: its task follow-up role changed (%q to %q) while the runtime works", st.SupervisionRole(), p.terms.role),
			sessionexec.Refusal(assistantwire.CodeConversationBusy, i18n.T(i18n.From(ctx), "rpc-errors.assistant_supervision_busy"), nil)
	}
	return p.Defer(st), nil
}

// Defer has the message go in on the opening the runtime runs on, which st, the conversation's record, has. It returns
// the operator's log line, "" when the policy stays the same.
func (p *RuntimeOpeningPlan) Defer(st record.View) (notice string) {
	t := &p.terms
	if p.runningPolicy != t.policy {
		notice = DeferredPolicyNotice(p.revision, st.SupervisionRole(), t.role)
	}
	p.fixed, t.policy, t.style, t.prompt = p.runningFixed, p.runningPolicy, st.StyleInstructions(), st.SystemPrompt()
	p.next, p.pending, t.roleKnown = nil, false, false
	return notice
}

// Retry is req as it goes another time, once the opening it brought is put off.
func (p *RuntimeOpeningPlan) Retry(req agentexec.SendRequest, st record.View) (_ agentexec.SendRequest, notice string) {
	notice = p.Defer(st)
	req.Supervision = new(p.System(st))
	req.Opening = cmp.Or(p.Opening(st), req.Opening)
	return req, notice
}

// Opening is the revision the runtime is told: the stored one's when the message brings none.
func (p *RuntimeOpeningPlan) Opening(st record.View) *agentexec.Opening {
	return RuntimeOpening(p.tells, cmp.Or(p.next, st.Opening()), p.cwd)
}

// System is the system layer the message goes in on.
func (p *RuntimeOpeningPlan) System(st record.View) string {
	return JoinOpeningSystemLayer(p.fixed, p.terms.policy, p.terms.style, p.terms.prompt, cmp.Or(p.next, st.Opening()).SkillList())
}

// Rotates: h starts a new session for the system layer, which it does not run on.
func (p *RuntimeOpeningPlan) Rotates(h RuntimeHost, st record.View) bool {
	return runtimeextras.PolicyRotates(h.SupervisionPolicyRotates(), p.carried, p.System(st),
		JoinOpeningSystemLayer(p.runningFixed, p.runningPolicy, st.StyleInstructions(), st.SystemPrompt(), st.Opening().SkillList()))
}

// Execution is e on the plan's opening.
func (p *RuntimeOpeningPlan) Execution(e modelswitch.Execution) modelswitch.Execution {
	e = EffectiveCacheWarmExecution(e, p.terms.policy, p.terms.style, p.terms.prompt)
	e.FixedInstructions = p.fixed
	return e
}

// StartParams are session.start's for a conversation req, on system, is the first message of. launcher is the one that
// keeps a read-only conversation from writing, "" for the runtime's own.
func (p *RuntimeOpeningPlan) StartParams(ctx context.Context, req agentexec.SendRequest, system, launcher string) map[string]any {
	t := p.terms
	params := map[string]any{"cwd": p.cwd, "assistant": true}
	nodekit.ApplyRuntimeRouterParams(params, t.router)
	if nodekit.VisitorRuntime(ctx) != "" {
		params["session_id"] = sessionassistant.NewIDFrom(ctx)
	}
	runtimeextras.CopyStartMemory(params, req)
	if req.Opening != nil {
		params["opening"] = req.Opening
	}
	runtimeextras.CopyStartLaunchParams(params, req, t.mode, system, t.supervised && !t.sender.Foreign())
	if req.EnforceReadonly || req.ReadonlySandbox != nil {
		if !t.agy && launcher != "" {
			params["launcher"] = launcher
		}
		runtimeextras.PutTurnLimits(params, agentexec.SendRequest{EnforceReadonly: req.EnforceReadonly, ReadonlySandbox: req.ReadonlySandbox})
	}
	return params
}

// Record is what the conversation's record takes of the message: its sender, origin and policy. The node adds where
// the conversation runs.
func (p *RuntimeOpeningPlan) Record(originKnown bool) recordwire.RuntimeSend {
	t := p.terms
	send := recordwire.RuntimeSend{
		From:   recordwire.SendOrigin{Origin: t.message.origin, Known: originKnown, Visitor: t.sender.visitor, Router: t.router},
		Policy: p.Policy(), Started: t.message.id == "", Main: t.main, HasInput: t.message.hasInput,
	}
	if t.sender.guest {
		send.Guest = &recordwire.GuestTools{Kind: recordwire.GuestKind(t.sender.kind), Tools: t.sender.tools}
	}
	return send
}

// Policy is the policy the message goes in on.
func (p *RuntimeOpeningPlan) Policy() recordwire.RuntimePolicy {
	t := p.terms
	return recordwire.RuntimePolicy{Policy: t.policy, Style: t.style, Prompt: t.prompt, Role: t.role,
		Supported: t.supervised, RoleKnown: t.roleKnown, Router: t.router}
}

// PendingOpening is the opening the message brings, nil for none.
func (p *RuntimeOpeningPlan) PendingOpening() *record.OpeningRecord { return p.next }

// DropsTools: the runtime loads the session again for the opening, and with it the tools.
func (p *RuntimeOpeningPlan) DropsTools() bool { return p.refreshed && p.next != nil }

// Context is live behind the fixed instructions, for a runtime that has no field for them.
func (p *RuntimeOpeningPlan) Context(live string) (string, error) {
	fixed, err := RuntimeContextFixed(p.terms.supervised, p.terms.sender.Foreign(), p.fixed, p.cwd, p.nonClaude)
	if err != nil || fixed == "" {
		return live, err
	}
	return JoinInstructionRemainderAndPolicy(prompts.RenderRuntimeInstructionRemainder(fixed), live), nil
}

// Fill gives the owner's message its context, live with the skills it picked, and its system layer.
func (p *RuntimeOpeningPlan) Fill(req *agentexec.SendRequest, system, live string, picked []assistantskills.Entry) {
	if p.terms.sender.Foreign() {
		return
	}
	if len(picked) > 0 {
		skills := localext.Instructions(picked)
		if live != "" {
			skills = strings.TrimSpace(live + "\n" + skills)
		}
		live = skills
	}
	req.Context = live
	if p.terms.supervised {
		req.Supervision = &system
	}
}

// Delivered is the opening the record takes once the message is in, nil when st has it. tools are those the runtime
// listed: it loads the session again for a new revision, so there is no digest to compare.
func (p *RuntimeOpeningPlan) Delivered(st record.View, tools string) *record.OpeningRecord {
	next := p.next.WithToolList(tools, "")
	if next == nil || st.Opening().Equal(next) {
		return nil
	}
	return next
}
