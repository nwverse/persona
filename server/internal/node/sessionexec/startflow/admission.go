package startflow

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/proto"
)

// Identity is the shared admission boundary for session calls.
type Identity interface {
	ResolveSessionAlias(method, id string) string
	ResolveAlias(id string) string
	CodexBlocked(id string) bool
	AdmitSession(context.Context, string, json.RawMessage) (context.Context, error)
}

// History checks the requested conversation using the existing storage and health boundaries.
type History interface {
	ResumeOutsideHealth(context.Context, string) bool
	ResumeHostRefusal(context.Context, string) error
}
type External interface {
	CheckExternal(context.Context, string, string) error
}

// Visitor applies the caller's isolation before a session lease is requested.
type Visitor interface {
	BindVisitor(context.Context, string, *SessionStartParams) (context.Context, error)
}

type Checkpoints interface {
	Wait(context.Context, string) error
}

// Backend supplies facts from the workspace, runtime owner and launcher inventory.
type Backend interface {
	PinBackend(context.Context, string, *string, bool) (context.Context, func(), error)
	CheckOwner(context.Context, string, string, proto.SessionRouteRef, bool) error
	EnsureLauncher(context.Context, string, string) error
	Workspace(context.Context) (backend, task bool)
}

type Admission struct {
	ids         Identity
	history     History
	external    External
	visitor     Visitor
	backend     Backend
	panes       *panes.PaneBook
	rows        RuntimeRows
	servers     sessionexec.AppServerRoutes
	checkpoints Checkpoints
}

func NewAdmission(ids Identity, history History, external External, visitor Visitor, backend Backend, panes *panes.PaneBook, rows RuntimeRows, servers sessionexec.AppServerRoutes, checkpoints Checkpoints) Admission {
	return Admission{ids, history, external, visitor, backend, panes, rows, servers, checkpoints}
}
func Admit(n Identity, visitor Visitor, ctx context.Context, method string, p *SessionStartParams, params json.RawMessage) (_ context.Context, id string, err error) {
	ctx, err = visitor.BindVisitor(ctx, method, p)
	if err != nil {
		return nil, "", err
	}
	if Reserved(p.SessionID, p.ResumeSessionID, p.NewSessionID) {
		return nil, "", ErrReserved
	}
	id = p.SessionID
	if id == "" && devicewire.IsSessionStart(method) {
		id = p.ResumeSessionID
	}
	if id != "" {
		id = n.ResolveSessionAlias(method, id)
	}
	ctx, err = n.AdmitSession(ctx, id, params)
	return ctx, id, err
}

// Settle decides which session an admitted start names and whose it is, and fetches what its launcher needs.
// The order decides which of two refusals the manager reads. release lets a pinned workspace go.
func (n Admission) settle(ctx context.Context, method string, p *SessionStartParams, params json.RawMessage) (_ context.Context, release func(), err error) {
	release = func() {}
	defer func() {
		if err != nil {
			release()
		}
	}()
	// Before anything else reads the id (a backend session's pin, an alias, a Codex thread, a runtime's session): an
	// extension's resume of a conversation the hub does not list goes on only for one this computer has outside the
	// health space (#10941). A refusal that holds for any id comes first (resumeHostRefusal): an engine that is away
	// may have it, and the owner's resume is told the same, whatever the id.
	if p.ResumeOutsideHealth && p.ResumeSessionID != "" && !n.history.ResumeOutsideHealth(ctx, p.ResumeSessionID) {
		if err := n.history.ResumeHostRefusal(ctx, p.Host); err != nil {
			return nil, release, err
		}
		return nil, release, termflow.ResumeUnknown()
	}
	if method == "session.start" && p.ResumeSessionID != "" {
		if ctx, release, err = n.backend.PinBackend(ctx, p.ResumeSessionID, &p.Cwd, true); err != nil {
			return nil, release, err
		}
	}
	if t := n.panes.View().Attached(p.SessionID); t != "" { // the thread a waiting Codex became since the client looked
		p.SessionID, params = t, WithSessionID(params, t)
	}
	params = ResolveAliases(n.ids, method, p, params)
	p.ClearContentTaint = p.ClearContentTaint && ClearContentTaintExact(params)
	if method == "session.start" && p.ResumeSessionID != "" {
		if err := n.checkpoints.Wait(ctx, p.ResumeSessionID); err != nil {
			return nil, release, err
		}
	}
	if err := IdentityConflict(n.ids, method, p); err != nil {
		return nil, release, err
	}
	if err := n.external.CheckExternal(ctx, p.ResumeSessionID, p.Host); err != nil {
		return nil, release, err
	}
	route, hasRoute, err := Route(ctx, params)
	if err != nil {
		return nil, release, err
	}
	if hasRoute {
		ctx, p.SessionID = sessionexec.ApplyRoute(ctx, p.SessionID, route, n.servers)
	}
	if err := n.backend.CheckOwner(ctx, method, p.SessionID, route, hasRoute); err != nil {
		return nil, release, err
	}
	// A Persona-managed provider whose secrets this computer has not fetched yet: fetched before anything runs it
	// (managed.go; the manager refuses one out of this computer's scope).
	if err := n.backend.EnsureLauncher(ctx, method, p.Launcher); err != nil {
		return nil, release, err
	}
	return ctx, release, nil
}

func ResolveAliases(n Identity, method string, p *SessionStartParams, params json.RawMessage) json.RawMessage {
	if !strings.HasPrefix(method, "session.") {
		return params
	}
	if id := n.ResolveSessionAlias(method, p.SessionID); p.SessionID != "" && id != p.SessionID {
		p.SessionID, params = id, WithSessionID(params, id)
	}
	if id := n.ResolveAlias(p.ResumeSessionID); p.ResumeSessionID != "" && id != p.ResumeSessionID {
		p.ResumeSessionID, params = id, WithParam(params, "resume_session_id", id)
	}
	return params
}

// identityConflict refuses a call about a session whose id another source has too.
func IdentityConflict(n Identity, method string, p *SessionStartParams) error {
	if n.CodexBlocked(p.SessionID) && (strings.HasPrefix(method, "session.") || strings.HasPrefix(method, "terminal.") || method == "assistant.send" || method == assistantwire.DeviceAssistantAnswerAgain || method == "assistant.permissions.reset") {
		return sessionexec.Refusal("identity_conflict", "会话 ID 与另一来源重复，不能判断操作目标；未读取或发送", nil)
	}
	if n.CodexBlocked(p.ResumeSessionID) && devicewire.IsSessionStart(method) {
		return sessionexec.Refusal("identity_conflict", "会话 ID 与另一来源重复，不能恢复", nil)
	}
	return nil
}

// Route is the route the manager leased for a call, in its params or else in ctx.
func Route(ctx context.Context, params json.RawMessage) (proto.SessionRouteRef, bool, error) {
	route, present, valid := ParseRouteParamStrict(params)
	if present && !valid {
		return route, false, sessionexec.RouteUnavailable(route)
	}
	if !present {
		route, present = sessionexec.RouteFrom(ctx)
	}
	return route, present, nil
}

var ErrReserved = i18n.Err("web-bundle.restricted_session")

func Reserved(ids ...string) bool {
	return slices.ContainsFunc(ids, extwire.IsWebBundleReviewSession)
}
