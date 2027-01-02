package node

import (
	"context"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/telemetry"
)

// codexSend sends to a Codex pane, or to a TRAE CLI's, which shows the same screen.
type codexSend struct {
	paneSend
	waitsForPaste bool // codexstart.PasteTiming.Waits
}

// send puts the message into the running Codex of pane, after the switch it carries out: to its app-server while that
// has the turn, else into its box.
func (c codexSend) Send(ctx context.Context, pane string) error {
	n, id := c.n, c.id
	if _, handled, err := termflow.SwitchFirst(n.switchingFor(c.opts), ctx, id, pane, c.kind, c.msg, c.opts); handled {
		return err
	}
	// On the default terminal route a modern Codex still runs its thread on the shared
	// app-server daemon (codex_daemon.go). While a turn is active, steer there or
	// use thread/queue/add so session.send answers {queued:true} at once and the
	// projected queue renders the row + Send now; typing it into the TUI would block the
	// echo until turn end (#21867 real-UI acceptance). An idle session keeps the terminal
	// path below, and a route whose pane lease is gone stays route_unavailable (#18551).
	useQueue, err := n.codexTerminalQueueDispatch(ctx, id)
	if err != nil {
		return err
	}
	if useQueue {
		return telemetry.NodeSendOf(ctx).Via("codex_app").Handed(n.codexPool.SendInput(ctx, id, c.msg.Text, c.msg.Images, c.opts.Steer))
	}
	if route, ok := sessionexec.RouteFrom(ctx); (!ok || route.Kind != proto.SessionRouteTerminal) && n.codexPool.Joined(id) {
		// On its app-server (codex_daemon.go): a turn or a steer, nothing typed — a draft in its box stays as it is.
		return telemetry.NodeSendOf(ctx).Via("codex_app").Handed(n.codexPool.SendInput(ctx, id, c.msg.Text, c.msg.Images, c.opts.Steer))
	}
	return c.deliver(ctx, pane)
}

// traexSend sends to a TRAE CLI: Codex's terminal, without its app-server and its switch.
type traexSend struct{ codexSend }

func (t traexSend) Send(ctx context.Context, pane string) error { return t.deliver(ctx, pane) }

// deliver types the message into the box and sees it leave.
func (c codexSend) deliver(ctx context.Context, pane string) error {
	n, id := c.n, c.id
	if err := n.terminalInput().Enter(ctx, id, pane, n.cli(c.kind), n, c.opts); err != nil {
		return err
	}
	text, err := termflow.WithSkillsAndImages(n, ctx, id, c.msg.Text, c.msg, c.skills)
	if err != nil {
		return err
	}
	telemetry.NodeSendOf(ctx).Via("terminal").Mark("preflight_done", true)
	if err := n.composer().Deliver(ctx, terminalPaneHost{n}, id, pane, text, c.waitsForPaste); err != nil {
		return err
	}
	n.terminalInput().PromptTyped(ctx, id, pane, text, false)
	return nil
}

func (p terminalPaneHost) PromptFailed(id, pane string, err error) error {
	return p.n.terminalInput().PromptFailed(id, pane, err)
}
