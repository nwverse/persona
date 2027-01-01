package hooks

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// EventOutput preserves an existing plugin, checkpoint or receipt response.
type EventOutput struct{ value any }

func Event(value any) EventOutput { return EventOutput{value} }

type Boundaries interface {
	Readonly(context.Context, nodeclient.Request, hookwire.Input) (EventOutput, bool)
	ExecutionBoundary(context.Context, nodeclient.Request, hookwire.Input) (EventOutput, bool)
}
type TurnEvents interface {
	ObserveProcess(hookwire.Input, bool)
	ViewStop(context.Context, bool, hookwire.Input) EventOutput
	LiveTurnHook(hookwire.Input)
	NotePersonaHook(string, int)
	FollowClaudeResumeMode(string, string, bool)
}
type CompletionEvents interface {
	Categories(string)
	PostToolWrites(hookwire.Input)
	Probe() []proto.Session
}
type Compaction interface {
	Checkpoint(context.Context, hookwire.Input, func(string) bool) EventOutput
	CompactDiscussion(string) bool
	Recovery(context.Context, nodeclient.Request, hookwire.Input) EventOutput
	IdleCompact(string, string) bool
}
type SessionList interface{ NotifySessions() }
type Dispatcher struct {
	observation Observation
	peer        *rpc.Peer
	resident    bool
	boundaries  Boundaries
	turns       TurnEvents
	completion  CompletionEvents
	compact     Compaction
	sessions    SessionList
	tools       Tools
}

func (o Observation) Live(peer *rpc.Peer, resident bool, boundaries Boundaries) Dispatcher {
	return Dispatcher{observation: o, peer: peer, resident: resident, boundaries: boundaries}
}
func (d Dispatcher) WithEvents(turns TurnEvents, completion CompletionEvents, compact Compaction, sessions SessionList) Dispatcher {
	d.turns, d.completion, d.compact, d.sessions = turns, completion, compact, sessions
	return d
}
func (d Dispatcher) WithTools(tools Tools) Dispatcher { d.tools = tools; return d }

func (d Dispatcher) report(ctx context.Context, req nodeclient.Request, in hookwire.Input, stop string) {
	s := d.observation.state
	s.out.Observe(ctx, d.peer, s.spool, d.resident, req, in, stop)
}

// Handle owns the order of the live hook. Even during a disconnect the
// boundaries, stop checks and completion receipts still have work to do.
func (d Dispatcher) Handle(ctx context.Context, req nodeclient.Request, owns func(string) bool, postWrite *func()) (any, error) {
	var in hookwire.Input
	if json.Unmarshal(req.Input, &in) != nil {
		if req.DispatchReadonly {
			return Deny(i18n.T(i18n.From(ctx), "node-dispatch-readonly.unavailable", i18n.Args{"subject": "PreToolUse"})), nil
		}
		return nil, nil
	}
	sid := string(in.SessionID)
	ctx = WithCall(ctx, req)
	obs := d.observation
	defer obs.state.EnterFlight(sid)()
	if out, blocked := d.boundaries.Readonly(ctx, req, in); blocked {
		return out.value, nil
	}
	if out, blocked := d.boundaries.ExecutionBoundary(ctx, req, in); blocked {
		return out.value, nil
	}
	if req.ReadonlyOnly || !obs.accepts(req, in) {
		return nil, nil
	}
	d.turns.ObserveProcess(in, req.Resume)
	if repair := d.turns.ViewStop(ctx, req.ReportOnly, in); repair.value != nil {
		return repair.value, nil
	}
	if hold := holdStop(ctx, d.peer, obs.facts, req, in); hold != nil {
		return hold, nil
	}
	stop := obs.state.turns.Record(req, in, time.Now())
	if !req.ReportOnly {
		if !req.Resume {
			d.turns.LiveTurnHook(in)
		}
		receipts := d.tools.approvals.receipts
		switch in.HookEventName {
		case "PreCompact":
			return d.preCompact(ctx, req, in, owns), nil
		case "SubagentStop":
			if !req.Resume {
				return receipts.Observe(in, nil, nil), nil
			}
			return nil, nil
		case "Stop", "SessionStart", "UserPromptSubmit":
			d.completion.Categories(req.CategoriesFile)
			receipts.Boundary(in.HookEventName, sid, string(in.AgentID), in.Source, req.Resume)
			if in.HookEventName == "SessionStart" && in.Source == "compact" && obs.state.turns.HasIdleCompact(sid) {
				d.sessions.NotifySessions()
			}
		case "PostToolUse", "PostToolUseFailure":
			return d.completed(ctx, req, in, stop, owns, postWrite), nil
		}
	}
	if d.peer == nil {
		return nil, nil
	}
	if req.ReportOnly {
		obs.sessions.RememberTranscript(in)
		d.report(ctx, req, in, stop)
		return nil, nil
	}
	if nodeclient.ValidSessionID(sid) {
		d.turns.NotePersonaHook(sid, req.AgentPID)
	}
	if obs.panes.DrivesPane(req.Pane) {
		obs.panes.BindPaneSeen(req.Pane, sid, time.Now)
		if in.HookEventName == "SessionStart" {
			obs.panes.NoteSessionStart(req.Pane, sid)
		}
	}
	if in.HookEventName == "SessionStart" {
		obs.panes.ResumeOnSessionStart(req.Pane, sid)
	}
	if in.PermissionMode != "" {
		d.turns.FollowClaudeResumeMode(sid, in.PermissionMode, false)
		if in.PermissionMode != proto.ModePlan {
			d.tools.modes.ClearPlanSelfEntered(sid)
		}
	}
	obs.sessions.RememberTranscript(in)
	if !req.Resume {
		d.report(ctx, req, in, stop)
	}
	return d.dispatch(ctx, req, in, owns)
}

func (d Dispatcher) preCompact(ctx context.Context, req nodeclient.Request, in hookwire.Input, owns func(string) bool) any {
	scan, cancel := context.WithTimeout(ctx, 1300*time.Millisecond)
	defer cancel()
	sid := string(in.SessionID)
	if req.Resume || in.AgentID != "" || !nodeclient.ValidSessionID(sid) || d.tools.approvals.session.AwaitLoaded(scan) != nil {
		return nil
	}
	if d.observation.facts.IsAssistant(in) {
		return d.compact.Checkpoint(scan, in, owns).value
	}
	if d.compact.IdleCompact(sid, in.TranscriptPath) && d.observation.state.turns.BeginIdleCompact(sid, time.Now()) {
		d.sessions.NotifySessions()
	}
	return nil
}

func (d Dispatcher) completed(ctx context.Context, req nodeclient.Request, in hookwire.Input, stop string, owns func(string) bool, postWrite *func()) any {
	a := d.tools.approvals
	success := in.HookEventName == "PostToolUse"
	if in.ToolName == "AskUserQuestion" && success {
		a.questions.Complete(in, time.Now())
	}
	if d.peer != nil && !req.Resume && ReportedEvent(in) {
		d.observation.sessions.RememberTranscript(in)
		d.report(ctx, req, in, stop)
	}
	out := a.receipts.Result(in.HookEventName, PermissionScope(in), string(in.ToolUseID), PermissionKey(in))
	if !req.Resume && success {
		out = a.receipts.Observe(in, d.completion.Probe(), out)
		d.completion.PostToolWrites(in)
	}
	if !req.Resume && in.AgentID == "" && d.peer != nil {
		if success && postWrite != nil {
			out, *postWrite = a.receipts.Attach(ctx, string(in.SessionID), in.ToolName, out, owns, d.peer.Call)
		}
		if !success {
			out = a.receipts.ToolError(ctx, in, out, d.peer.Call)
		}
	}
	return out
}
