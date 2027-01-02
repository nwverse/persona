package node

import (
	"cmp"
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/telemetry"
)

// paneSend is one message on its way into the pane of an agent, a kind, after the admission every message shares.
type paneSend struct {
	n        *Node
	id, kind string
	msg      inputwire.Message // the message as it was sent
	skills   string            // the instructions of the skills it names, "" for none
	opts     inputwire.SendOptions
}

func (n *Node) PaneDriver(id, kind string, msg inputwire.Message, opts inputwire.SendOptions, skills string) termflow.Driver {
	kind = cmp.Or(kind, "claude")
	return n.cli(kind).owner(paneSend{n: n, id: id, kind: kind, msg: msg, opts: opts, skills: skills})
}

func (paneSend) EscStops(context.Context, string, host.Agent, bool) bool { return true }

func (n *Node) AppInput(ctx context.Context, id string, msg inputwire.Message, steer bool) (bool, error) {
	if route, ok := sessionexec.RouteFrom(ctx); ok && route.Kind == proto.SessionRouteAppServer {
		return true, telemetry.NodeSendOf(ctx).Via("codex_app").Handed(n.codexPool.SendInput(ctx, id, msg.Text, msg.Images, steer))
	}
	if handled, err := n.codexPool.SendCreatedApp(ctx, id, msg.Text, msg.Images, steer); handled {
		return true, telemetry.NodeSendOf(ctx).Via("codex_app").Handed(err)
	}
	if route, ok := sessionexec.RouteFrom(ctx); !ok || route.Kind != proto.SessionRouteTerminal {
		if n.externalCodex(id) {
			if n.handoff().Resumable(ctx, id, n.inspectList(nil)) { // nothing runs it: a stopped agent takes no messages (stopped.go, #4754)
				return true, termflow.StoppedRefusal(id)
			}
			return true, telemetry.NodeSendOf(ctx).Via("codex_app").Handed(n.codexPool.SendInput(ctx, id, msg.Text, msg.Images, steer))
		}
	}

	return false, nil
}

func (n *Node) OutsideInput(ctx context.Context, id string, msg inputwire.Message, steer bool) (bool, error) {
	if steer {
		if err := n.steerOutside(ctx, id); err != nil {
			return true, err
		}
	}
	if handled, err := n.sendOutside(ctx, id, msg.Text, msg.Images); handled {
		return true, telemetry.NodeSendOf(ctx).Via("outside").Handed(err)
	}
	return false, nil
}

func (n *Node) DesktopInput(ctx context.Context, id string, msg inputwire.Message, opts inputwire.SendOptions) (bool, error) {
	if cur := n.desktopWentOn(ctx, id); cur != "" {
		return true, telemetry.NodeSendOf(ctx).Via("desktop_app").Handed(n.sendWentOn(ctx, id, cur, msg.Text, msg.Images, opts))
	}
	// A session of the desktop app's sidebar that nothing runs: the app opens it, and the message goes to its inbox,
	// not to a claude --resume of ours (claudedesktop_open.go).
	if handled, err := n.sendThroughDesktopApp(ctx, id, msg.Text, msg.Images); handled {
		return true, telemetry.NodeSendOf(ctx).Via("desktop_app").Handed(err)
	}

	return false, nil
}

func (n *Node) RuntimeInput(ctx context.Context, id string, msg inputwire.Message, opts inputwire.SendOptions) (bool, error) {
	if runtimeowner.IsEngine(n.StartKind(ctx)) {
		return true, telemetry.NodeSendOf(ctx).Via("runtime").Handed(n.continueInRuntime(ctx, id, msg.Text, msg.Images, string(opts.ClientMsgID)))
	}

	return false, nil
}

func (n *Node) ResumeInput(ctx context.Context, id string, msg inputwire.Message, opts inputwire.SendOptions, skills string) error {
	r := n.resumeWith(id, opts)
	fresh := n.sessionLaunch.Branches(&n.mu, n.state).Pending(id)
	s, err := n.start(ctx, r.cwd, r.launcher, "", id, r.workspaceID, r.mode, r.effort, r.tab, "", "", r.execution)
	if err != nil {
		if fresh {
			return forkResumeFailed(ctx, id, err) // the branch's chat says why its first message did not go (#22976)
		}
		return err
	}
	n.sessionLaunch.Branches(&n.mu, n.state).Started(id)
	// start returns early when Claude comes up blocked (a dialog of its own): the text would answer it.
	if err := n.terminalInput().Check(ctx, s.PaneID, n.cli("claude"), inputwire.SendOptions{}); err != nil {
		return err
	}
	return claudeSend{paneSend{n: n, id: id, msg: msg, opts: opts, skills: skills}}.deliver(ctx, s.PaneID)
}

func (n *Node) InputAccess(ctx context.Context, id string) error {
	if err := n.awaitStateLoaded(ctx); err != nil {
		return err
	}
	if isGuest, isRoom, _, _, _ := n.guests(nil).Resolve(id, ""); isGuest {
		if isRoom {
			return assistantguest.ErrRoomRecord
		}
		return assistantguest.ErrAgent
	}

	return n.relay().Recheck(ctx, id, n.listing().List)
}

func (n *Node) AssistantInput(id string) bool {
	return n.isAssistantSession(id) || n.runtimeAssistant(id)
}

func (n *Node) RequiresResume(id string) bool {
	return n.identityReader().Path(id) != "" || n.traexPath(id) != ""
}

func (n *Node) CanOpen(id string) bool {
	return n.sessionLaunch.Branches(&n.mu, n.state).Pending(id) || n.desktopSession(id)
}

func (n *Node) HasHistory(id string) bool {
	return n.claudeTranscript(id, true) != "" || n.RequiresResume(id)
}

func (n *Node) SteerBlocked(id string) bool {
	return n.steerBlocked(id) || n.pluginCompactionLive(id, time.Now()) != nil
}

func (n *Node) PaneStatus(id string, a host.Agent, now time.Time) string {
	return n.liveStatusIn(id, a, now, nil)
}

func (n *Node) relay() termflow.Relay {
	routes := n.terminalRoutes()
	return termflow.NewRelay(routes, n, n, n)
}

func (n *Node) CanFrontQueue(id string) bool {
	status := n.Assistants().Status(id)
	return status.Alive && status.Agent == "claude"
}

func (n *Node) CanInterject(id string) bool {
	if !n.runtimeAssistant(id) {
		return false
	}
	h, _, ok := n.runtimes.Belongs(id)
	return ok && h != nil && h.Traits().CompanionSteer
}

func (n *Node) InterruptNative(ctx context.Context, id, kind string) (bool, error) {
	if h, _, ok := n.runtimes.Belongs(id); ok && h != nil {
		return true, n.assistantInterruptRuntime(ctx, id, "a2a_urgent", "urgent_delivery")
	}
	if n.codexPool.Joined(id) || n.externalCodex(id) {
		return true, n.codexPool.InterruptSession(ctx, id)
	}
	if n.isAssistantSession(id) {
		return true, n.interruptAssistantTarget(id)
	}
	if !n.cli(kind).SteerGate(id) {
		return true, termflow.RelayBusy()
	}

	return false, nil
}
