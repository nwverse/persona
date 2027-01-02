package secgate

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/secgate/taskboundary"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/readonlycmd"
)

// HookRecords reads the current session after the initial state load.
type HookRecords interface {
	RecordsLoaded() bool
	AwaitLoaded(context.Context) error
	SessionBoundaryConstraints(string) *proto.BoundaryConstraints
	ReportReadonlyStop(context.Context, string, json.RawMessage)
}

type ReadonlyCommands interface {
	ReadonlyClassifier(context.Context, string, func() string) readonlycmd.ExternalClassifier
}

// HookGuard applies the same session records and command policy to both checks.
type HookGuard struct {
	state     *record.Store
	turns     *hooks.Turns
	records   HookRecords
	commands  ReadonlyCommands
	home, dir string
}

func NewHookGuard(state *record.Store, turns *hooks.Turns, records HookRecords, commands ReadonlyCommands) HookGuard {
	return HookGuard{state: state, turns: turns, records: records, commands: commands}
}

func (g HookGuard) WithDirectories(home, dir string) HookGuard {
	g.home, g.dir = home, dir
	return g
}

func (n HookGuard) Readonly(ctx context.Context, req nodeclient.Request, in hookwire.Input) (hooks.EventOutput, bool) {
	sid, stCwd := string(in.SessionID), ""
	classify := n.commands.ReadonlyClassifier(ctx, sid, func() string { return stCwd })
	lookup := func() (string, bool, bool) {
		st, ok := n.state.Get(sid)
		stCwd = st.Cwd()
		return st.Cwd(), st.DispatchReadonly(), ok
	}
	if verdict, enforced := EvaluateDispatchReadonly(in.HookEventName, sid, in.ToolName, in.ServerName(), json.RawMessage(in.ToolInput), in.Cwd, req.ReportOnly, req.DispatchReadonly, lookup, func() error { return n.records.AwaitLoaded(ctx) }, classify, n.dir, identity.DataDir(n.home)); enforced {
		out, blocked := n.turns.ReadonlyDecision(ctx, in, verdict, n.records.ReportReadonlyStop)
		return hooks.Event(out), blocked
	}
	return hooks.EventOutput{}, false
}

func (n HookGuard) ExecutionBoundary(ctx context.Context, req nodeclient.Request, in hookwire.Input) (hooks.EventOutput, bool) {
	if req.ReportOnly || (in.HookEventName != "PreToolUse" && in.HookEventName != "PermissionRequest") {
		return hooks.EventOutput{}, false
	}
	if !n.records.RecordsLoaded() {
		_ = n.records.AwaitLoaded(ctx)
	}
	sid := string(in.SessionID)
	bc := n.records.SessionBoundaryConstraints(sid)
	if !bc.Active() {
		return hooks.EventOutput{}, false
	}
	st, _ := n.state.Get(sid)
	dec := taskboundary.Evaluate(bc, n.home, st.Cwd(), in.Cwd, in.ToolName, in.ServerName(), json.RawMessage(in.ToolInput), nil, n.commands.ReadonlyClassifier(ctx, sid, func() string { return st.Cwd() }), n.dir, identity.DataDir(n.home))
	if !dec.Denied() {
		return hooks.EventOutput{}, false
	}
	return hooks.Event(nodekit.BoundaryDenyPayload(in.HookEventName, dec.Reason())), true
}
