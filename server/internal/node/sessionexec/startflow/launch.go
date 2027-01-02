package startflow

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/startreceipt"
	"github.com/nwverse/persona/server/internal/proto"
)

// Driver applies the capabilities of the selected host to an admitted request.
type Driver interface {
	DesktopLauncher(string) bool
	CheckStopLoss(*SessionStartParams) error
	AllowsAliases(context.Context, *SessionStartParams) bool
	DispatchStart(context.Context, string, SessionStartParams) (*inputwire.StartReply, error)
}

type Launch struct {
	receipts  Receipts
	admission Admission
	driver    Driver
}

func NewLaunch(receipts Receipts, admission Admission, driver Driver) Launch {
	return Launch{receipts, admission, driver}
}

func (n Launch) Start(ctx context.Context, method string, p SessionStartParams, raw json.RawMessage) (any, error) {
	if backend, task := n.admission.backend.Workspace(ctx); backend && !task && n.driver.DesktopLauncher(p.Launcher) {
		return nil, sessionexec.Refusal("backend_workspace_unsupported", "Desktop launchers are unsupported for non-task backend workspaces.", nil)
	}
	if method == "session.start" && p.ResumeSessionID == "" {
		ctx = sessionexec.WithStartCaller(ctx, time.Now(), time.Duration(p.ReplyWithinMS)*time.Millisecond, p.TodoCreationID)
	}
	ctx, _, err := Admit(n.admission.ids, n.admission.visitor, ctx, method, &p, raw)
	if err != nil {
		return nil, err
	}
	return n.admitted(ctx, method, p, raw)
}

// Wake validates the stopped session after the relay has acquired its route.
func (n Launch) Wake(ctx context.Context, params json.RawMessage, p SessionStartParams, text string) (any, error) {
	if route, routePresent, routeValid := ParseRouteParamStrict(params); routePresent {
		if !routeValid {
			return nil, sessionexec.RouteUnavailable(route)
		}
		ctx = sessionexec.WithSessionRoute(ctx, route)
	}
	id := n.admission.ids.ResolveAlias(p.SessionID)
	recorded, _ := n.receipts.records.Get(id)
	cause := recorded.StopCause()
	if cause != proto.StopIdle && cause != proto.StopRestart {
		return nil, sessionexec.Refusal("a2a_session_busy", "A2A can resume a session only after an idle stop or restart", nil)
	}
	if Reserved(id) {
		return nil, ErrReserved
	}
	// A wake resumes the existing session. Never let start-only options
	// such as a new launcher or permission mode ride along from the wire.
	start := SessionStartParams{ResumeAutomatic: true, ResumeSessionID: id, Prompt: text, ClientMsgID: p.ClientMsgID,
		MessageSource: p.MessageSource, ModelSource: p.ModelSource, ContentTaint: p.ContentTaint}
	return n.admitted(ctx, "session.start", start, nil)
}
func (n Launch) check(ctx context.Context, p *SessionStartParams) error {
	if err := p.ModelAliases.Validate(); err != nil {
		return err
	}
	if err := p.Orchestrator.Validate(); err != nil {
		return sessionexec.Refusal("invalid_orchestrator_model", err.Error(), nil)
	}
	p.Orchestrator = p.Orchestrator.Normalized()
	if err := n.driver.CheckStopLoss(p); err != nil {
		return err
	}
	if p.Orchestrator != nil && p.ResumeSessionID != "" {
		return sessionexec.Refusal("orchestrator_override_unsupported", "orchestrator settings require a new Antigravity session", nil)
	}
	if (p.IsSubagent || p.ParentSessionID != "" || p.ParentMachineID != "" || p.SubagentOrigin != "") && p.ResumeSessionID != "" {
		return sessionexec.Refusal("subagent_resume_unsupported", "subagent provenance requires a new session", nil)
	}

	if len(p.ModelAliases) != 0 {
		if !n.driver.AllowsAliases(ctx, p) {
			return sessionexec.Refusal("model_aliases_unsupported", "model_aliases require a new Claude Code terminal session", nil)
		}

	}
	return nil
}

// A wake arrives here with the route already admitted by its relay.
func (n Launch) admitted(ctx context.Context, method string, p SessionStartParams, raw json.RawMessage) (result any, resultErr error) {
	ctx, release, err := n.admission.settle(ctx, method, &p, raw)
	if err != nil {
		return nil, err
	}
	defer release()
	backend, _ := n.admission.backend.Workspace(ctx)
	startKey := proto.StartIdempotencyKey(p.IdempotencyKey)
	if startKey == "" && p.OpID != "" && p.ResumeSessionID == "" && p.InPane == "" {
		key := proto.StartIdempotencyKey(p.OpID)
		if _, err := key.IssuedAt(); err == nil {
			startKey = key // same reservation even through an older manager
		}
	}
	if startKey != "" {
		if p.ResumeSessionID != "" || p.InPane != "" {
			return nil, sessionexec.Refusal("invalid_params", "idempotency_key requires a new Agent", nil)
		}
		replay, finish, err := n.receipts.store.Begin(ctx, n.receipts.dir, startKey)
		if err != nil {
			return nil, err
		}
		if finish == nil {
			return replay, nil
		}
		defer startreceipt.Finish(finish, &result, &resultErr, n.receipts.binding.logf)
		ctx = context.WithValue(ctx, startOwnerKey{}, &Handover{})
	}
	if err := n.check(ctx, &p); err != nil {
		return nil, err
	}
	if p.ResumeSessionID == "" && p.OpID != "" {
		existing, finishOp, err := n.receipts.Begin(ctx, p.OpID)
		if err != nil {
			return nil, err
		}
		if existing != nil {
			return n.receipts.binding.Result(existing, nil, "", p.CreationID, p.Incarnation, p.TodoCreationID)
		}
		defer func() {
			var s *proto.Session
			if reply, ok := result.(*inputwire.StartReply); ok && reply != nil && resultErr == nil {
				s = reply.Session
			}
			finishOp(s)
		}()
	}
	if p.ResumeSessionID == "" && (p.ExclusiveWorkspace || backend) && strings.TrimSpace(p.Cwd) != "" {
		releaseWS, ok := n.receipts.log.beginWorkspaceStart(p.Cwd)
		if !ok {
			return nil, sessionexec.Refusal(proto.CodeWorkspaceStartInFlight, "Another task session is already starting in this workspace.", struct {
				Retryable bool `json:"retryable"`
			}{true})
		}
		defer releaseWS()
		if p.ExclusiveWorkspace {
			if existing, active := LiveSessionInWorkspace(p.Cwd, n.admission.rows, n.admission.panes); active {
				return nil, sessionexec.Refusal(proto.CodeWorkspaceSessionActive, "A live session is already running in this workspace.", struct {
					Session string `json:"session_id"`
				}{existing.SessionID})
			}
		}
	}
	reply, err := n.driver.DispatchStart(ctx, method, p)
	if reply == nil {
		return nil, err
	}
	return reply, err
}
