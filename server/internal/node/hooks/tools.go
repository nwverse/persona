package hooks

import (
	"cmp"
	"context"
	"encoding/json"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
	"github.com/nwverse/persona/server/internal/toolfold"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

type PlanModes interface {
	EnterPlanMode(string, string)
	ClearPlanSelfEntered(string)
}
type AnswerOnly interface {
	Deny(string, string, time.Time) (string, bool)
}
type ToolAccess interface {
	ResumeRefusal(string) (string, bool)
	VisibleTool(context.Context, string, string, string) bool
	RestrictedTool(string, string) string
	ComputerTool(context.Context, hookwire.Input) (string, bool)
}
type BashRisk interface {
	PasswordCommand(string) bool
	DocumentWrite(json.RawMessage) bool
	Loaded() bool
	Tainted(string) bool
	Constrained(string) bool
}
type GuestLookup interface {
	Lookup(string, string, bool) (bool, bool, string, []string, string)
}
type CardContext interface {
	CardDirectory(hookwire.Input) (string, string)
	TranscriptTitle(string) string
}
type Tools struct {
	approvals Approvals
	modes     PlanModes
	answers   AnswerOnly
	access    ToolAccess
	bash      BashChecks
	risk      BashRisk
	guests    GuestLookup
	cards     CardContext
	interval  time.Duration
	gone      func(int, string) bool
}

func NewTools(approvals Approvals, modes PlanModes, answers AnswerOnly, access ToolAccess) Tools {
	return Tools{approvals: approvals, modes: modes, answers: answers, access: access}
}
func (t Tools) WithBash(checks BashChecks, risk BashRisk, guests GuestLookup) Tools {
	t.bash, t.risk, t.guests = checks, risk, guests
	return t
}
func (t Tools) WithCards(cards CardContext, interval time.Duration, gone func(int, string) bool) Tools {
	t.cards, t.interval, t.gone = cards, interval, gone
	return t
}

// beforeTool checks recovery and reply-only guards before recording plan
// entry. Visibility precedes even the ordinary Bash fast path.
func (t Tools) beforeTool(ctx context.Context, in hookwire.Input) Decision {
	sid := string(in.SessionID)
	if reason, deny := t.access.ResumeRefusal(sid); deny {
		return Deny(reason)
	}
	if reason, deny := t.answers.Deny(sid, in.ToolName, time.Now()); deny {
		return Deny(reason)
	}
	if in.ToolName == "EnterPlanMode" {
		t.modes.EnterPlanMode(sid, in.PermissionMode)
	}
	if name, ok := compat.PersonaMCPTool(in.ToolName); ok && !t.access.VisibleTool(ctx, sid, name, toolfold.SOTAAuthority(name)) {
		return Deny(i18n.Err("assistant-tool_visibility.refused").Error())
	}
	return Decision{}
}

// Ordinary Bash may skip the title lookup and agent watch only when no
// command check, guest restriction, write boundary or taint can apply.
func (t Tools) fastBash(req nodeclient.Request, in hookwire.Input, guest bool) bool {
	if in.HookEventName != "PreToolUse" || in.ToolName != "Bash" {
		return false
	}
	input := json.RawMessage(in.ToolInput)
	if cmd, ok := parseBashCommand(in.ToolInput); ok && (shellcmd.MentionsWord(cmd, "cua-driver") || t.risk.PasswordCommand(cmd)) {
		return false
	}
	sid := string(in.SessionID)
	return !t.risk.DocumentWrite(input) && t.risk.Loaded() && !guest &&
		!t.approvals.session.IsVisitor(in) && !t.approvals.session.IsAssistant(in) &&
		!req.WriteBoundary && !t.risk.Tainted(sid) && !t.risk.Constrained(sid)
}

// parseBashCommand parses the top-level "command" field from a Bash hook tool_input payload.
func parseBashCommand(input hookwire.Payload) (string, bool) {
	var c struct {
		Command string `json:"command"`
	}
	err := json.Unmarshal(input, &c)
	return c.Command, err == nil
}

func (t Tools) interaction(req nodeclient.Request, in hookwire.Input) proto.Interaction {
	sid, toolInput := string(in.SessionID), json.RawMessage(in.ToolInput)
	createdAt := time.Now().UTC() // legacy client without occurrence transport
	if req.CreatedAt != nil && !req.CreatedAt.IsZero() {
		createdAt = *req.CreatedAt
	}
	ix := proto.Interaction{
		ID: InteractionID(in, req.Attempt), SessionID: sid,
		CreatedAt: createdAt, ExpiresAt: time.Now().Add(nodeclient.HookTimeout).UTC(),
		ToolName: in.ToolName, ToolUseID: string(in.ToolUseID), ToolInput: toolInput,
		Resumable: req.Attempt != "", CanAttachReceipt: req.ResultContext && in.HookEventName == "PermissionRequest",
		AgentID: string(in.AgentID), AgentType: string(in.AgentType),
		MCPServerName: in.MCPServerName, MCPConfigSource: in.MCPConfigSource,
		ContextText: ApprovalContextText(in.LastAssistantMessage),
	}
	if in.MCPServer != nil {
		ix.MCPServerName, ix.MCPConfigSource = in.MCPServer.Name, in.MCPServer.Source
	}
	// A card of a headless conversation is placed in its directory, where it started, not where the model's last
	// `cd` left the hook: a health conversation's card in health/reports or /tmp is still the health space's (#2368).
	ix.Cwd, ix.ExecutionCwd = t.cards.CardDirectory(in)
	ix.SessionTitle = cmp.Or(t.cards.TranscriptTitle(sid), filepath.Base(ix.Cwd))
	return ix
}

func (d Dispatcher) dispatch(ctx context.Context, req nodeclient.Request, in hookwire.Input, owns func(string) bool) (any, error) {
	t := d.tools
	sid := string(in.SessionID)
	if in.HookEventName == "PreToolUse" {
		if decision := t.beforeTool(ctx, in); !decision.IsZero() {
			return decision, nil
		}
	}
	guest, _, _, _, _ := t.guests.Lookup(sid, in.Cwd, false)
	if t.fastBash(req, in, guest) {
		return nil, nil
	}
	ix := t.interaction(req, in)
	if AsksPhone(in) {
		var stop func()
		ctx, stop = WatchAgent(ctx, req.AgentPID, req.AgentStart, t.interval, t.gone)
		defer stop()
	}
	switch in.HookEventName {
	case "SessionStart":
		if in.Source == "compact" && d.compact.CompactDiscussion(sid) && (owns == nil || !owns(sid)) {
			return nil, nil
		}
		if recovery := d.compact.Recovery(ctx, req, in); recovery.value != nil {
			return recovery.value, nil
		}
		if brief := d.observation.state.briefs.Start(ctx, d.peer, d.observation.facts, req, in); brief != nil {
			return brief, nil
		}
		return nil, nil
	case "Elicitation":
		if !ElicitationInteraction(in, &ix) {
			return nil, nil
		}
		res, ok, err := t.approvals.card.Ask(ctx, ix)
		if err != nil || !ok {
			return nil, err
		}
		return hookwire.Elicited{Card: ix, Resolution: res}, nil
	case "PreToolUse", "PermissionRequest":
		if msg := t.access.RestrictedTool(sid, in.ToolName); msg != "" {
			if in.HookEventName == "PreToolUse" {
				return Deny(msg), nil
			}
			return hookwire.Refusal{Message: msg}, nil
		}
	default:
		return nil, nil
	}
	if in.HookEventName == "PreToolUse" {
		return t.preTool(ctx, req, in, ix)
	}
	a := t.approvals
	switch in.ToolName {
	case "ExitPlanMode":
		return a.exitPlan(ctx, in, ix)
	case "AskUserQuestion":
		return a.askQuestion(ctx, d.peer, req, in, ix)
	default:
		return PermissionOutput(DecidePermission(ctx, a.auth, a.session, a.checks, a.card, in, ix))
	}
}
func (t Tools) preTool(ctx context.Context, req nodeclient.Request, in hookwire.Input, ix proto.Interaction) (any, error) {
	if why, computer := t.access.ComputerTool(ctx, in); computer {
		if why != "" {
			return Deny(why), nil
		}
		return nil, nil
	}
	switch {
	case writeboundary.ToolKind(in.ToolName) == "file" || in.ToolName == "PowerShell":
		if req.WriteBoundary {
			_ = t.approvals.session.AwaitLoaded(ctx)
		}
		if decision, _ := t.bash.WriteBoundary(ctx, in, ix); !decision.IsZero() {
			return decision, nil
		}
		if in.ToolName == "PowerShell" {
			return hookwire.Continue{}, nil
		}
	case in.ToolName == "Bash":
		return DecideBash(ctx, t.approvals.session, t.bash, in, ix, req.WriteBoundary)
	case in.ToolName == "AskUserQuestion":
		if !QuestionInteraction(in, &ix) {
			return nil, nil
		}
		if proto.HasDuplicateQuestionText(ix.Questions) {
			return Deny(DuplicateQuestionReason), nil
		}
		// Let Claude draw the dialog. The permission request carries the phone card.
		t.approvals.questions.Before(in, time.Now())
	}
	return nil, nil
}
