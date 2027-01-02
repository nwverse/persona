package node

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/startflow"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/proto"
)

func init() {
	nodeRPC(proto.MethodStartStatus, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		return n.receipts().Status(ctx, raw)
	})
	nodeRPC(devicewire.MethodResumeSessionOnce, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		return n.books().Starts().Resume(ctx, n.dir, raw, func(raw json.RawMessage) (any, error) {
			var p startflow.SessionStartParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, fmt.Errorf("bad params: %w", err)
			}
			return n.sessionStarts().Start(ctx, "session.start", p, raw)
		})
	})
}

func (n *Node) startCommit() startflow.Commit {
	tabs := n.reclaimer()
	return startflow.NewCommit(n.sessionLaunch.Branches(&n.mu, n.state), n, tabs.ForWork(n), n.logf)
}

func (n *Node) receipts() startflow.Receipts {
	return startflow.NewReceipts(&n.sessionLaunch, n.books().Starts(), n.dir, n.state, n.startCommit())
}

func (n *Node) sessionStarts() startflow.Launch {
	var rows startflow.RuntimeRows
	if n.runtimes != nil {
		rows = n.runtimes
	}
	admission := startflow.NewAdmission(n, n, n.handoff(), startVisitor{}, n, &n.panes, rows, n.codexPool, &n.checkpoints)
	return startflow.NewLaunch(n.receipts(), admission, n)
}

// CheckOwner refuses a start whose leased runtime does not have the session, and one named after an Antigravity
// conversation that a terminal has open. Without a leased route session.start.work is also refused for a desktop
// Antigravity session whose owner is away or unclear, and for a Cursor conversation read from disk; runtimeForGen and
// cursorStored let session.start through.
func (n *Node) CheckOwner(ctx context.Context, method, id string, route proto.SessionRouteRef, hasRoute bool) error {
	var h *runtimeowner.Conn
	var gen, memRev uint64
	if hasRoute {
		if route.Kind != proto.SessionRouteRuntime {
			return nil // a leased app-server or terminal route has said whose the session is
		}
		var ok bool
		if h, id, gen, ok = n.runtimeForRouteGen(route); !ok {
			return sessionexec.RouteUnavailable(route)
		}
		var err error
		if gen, memRev, err = n.validateDesktopOwner(ctx, method, id, h, gen, true); err != nil {
			return err
		}
	}
	if _, _, held := n.agyOpenCall(method, id); held {
		return sessionexec.Refusal("agy_in_terminal", i18n.T(i18n.Default, "rpc-errors.agy_in_terminal"), nil)
	}
	if !hasRoute {
		if a, ok := n.panes.View().AgentOK(id); ok && a.Agent == "cursor" {
			return nil // a live Cursor pane owns its conversation
		}
		var err error
		if h, gen, memRev, err = n.runtimeForGen(ctx, method, id); err != nil {
			return err
		}
		if h == nil {
			if !n.cursorStored(method, id) {
				return nil
			}
			_, err = n.cursorOfflineCalls(ctx, method, id, nil)
			return err
		}
	}
	desktop, dctx := runtimeowner.IsAgyDesktopSessionID(id), runtimeextras.WithRuntimeDispatchCtx(ctx, gen, hasRoute)
	if desktop {
		dctx = runtimeextras.WithRuntimeDesktopDispatchCtx(ctx, gen, hasRoute, memRev)
	}
	_, err := n.runtimes.CheckDispatchCtx(h, id, desktop, runtimeextras.RuntimeDispatchFrom(dctx))
	return err
}

// PinBackend holds the task workspace that session id was started in, if any, and moves the call there.
func (n *Node) PinBackend(ctx context.Context, id string, cwd *string, resume bool) (context.Context, func(), error) {
	if localws.LaunchFrom(ctx) != nil {
		return ctx, func() {}, nil
	}
	b, lock, err := n.localWorkspace().PinBackendSession(ctx, id, *cwd, resume)
	if err != nil || b == nil {
		return ctx, func() {}, err
	}
	*cwd = b.Root()
	return b.Context(ctx), func() { lock.Close() }, nil
}

type startVisitor struct{}

func (startVisitor) BindVisitor(ctx context.Context, method string, p *startflow.SessionStartParams) (context.Context, error) {
	if p.VisitorBind != "" {
		if !p.Visitor || p.Guest != nil || p.ResumeSessionID != "" || !(method == "assistant.send" && p.NewSessionID != "" && p.SessionID == "" || method == "session.start" && p.Host == proto.HostAgy && p.SessionID != "" && p.InPane == "") {
			return nil, nodekit.ErrVisitorMismatch
		}
		ctx = nodekit.WithVisitorBinding(ctx, p.VisitorBind)
	}
	if p.VisitorRuntime != "" {
		if !p.Visitor || p.Guest != nil || p.ResumeSessionID != "" || !(method == "assistant.send" && p.NewSessionID != "" && p.SessionID == "" ||
			method == "session.start" && p.SessionID != "" && p.InPane == "") {
			return nil, nodekit.ErrVisitorMismatch
		}
		ctx = nodekit.WithVisitorRuntime(ctx, p.VisitorRuntime)
	}
	return ctx, nil
}

func (n *Node) Workspace(ctx context.Context) (bool, bool) {
	b := localws.LaunchFrom(ctx)
	return b != nil, b != nil && b.TaskDispatch()
}

func (n *Node) EnsureLauncher(ctx context.Context, method, launcher string) error {
	if name := nodekit.ManagedUser(method, launcher, ""); name != "" {
		if err := n.managed.Ensure(ctx, name, n); err != nil {
			return err
		}
	}
	return nil
}
