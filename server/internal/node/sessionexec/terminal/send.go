package terminal

import (
	"context"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/telemetry"
)

// Policy supplies decisions owned by guest, assistant and background-session managers.
type Policy interface {
	InputAccess(context.Context, string) error
	AssistantInput(string) bool
	AgentsListRefusal(string) error
}

// Alternatives deliver through an already running non-terminal session.
type Alternatives interface {
	AppInput(context.Context, string, inputwire.Message, bool) (bool, error)
	OutsideInput(context.Context, string, inputwire.Message, bool) (bool, error)
	DesktopInput(context.Context, string, inputwire.Message, inputwire.SendOptions) (bool, error)
	RuntimeInput(context.Context, string, inputwire.Message, inputwire.SendOptions) (bool, error)
}

type Effort interface {
	EffortBarrier(context.Context, string) error
}

type Sender struct {
	routes                       Routes
	resume                       Resume
	edits                        Effort
	stops                        Stops
	checkpoints, starts, changes sessionexec.Startup
	policy                       Policy
	alternatives                 Alternatives
	media                        Attachments
	drivers                      Drivers
}

func NewSender(routes Routes, resume Resume, edits Effort, stops Stops, checkpoints, starts, changes sessionexec.Startup, policy Policy, alternatives Alternatives, media Attachments, drivers Drivers) Sender {
	return Sender{routes, resume, edits, stops, checkpoints, starts, changes, policy, alternatives, media, drivers}
}

func (n Sender) Send(ctx context.Context, id, text string, images []proto.Image, opts inputwire.SendOptions) error {
	// A new turn must not start while the previous turn's checkpoint is still reading the working tree: otherwise
	// edits made by this turn would be attributed to the previous one (#12533).
	if err := n.checkpoints.Wait(ctx, id); err != nil {
		return err
	}
	telemetry.NodeSendOf(ctx).Mark("checkpoint_waited", true)
	if sessionexec.IsExitCommand(text) {
		release := n.routes.input.directory.Recovery().Take(id)
		defer release()
	}
	// Two sends at once (quick taps, two phones) would both find the box empty and type into each other, or the second
	// would see the first still in the box and be refused as a draft: one at a time, in the order they came.
	unlock, err := n.routes.input.directory.InputTurn(ctx, id, n.starts, n.changes)
	if err != nil {
		return err
	}
	defer unlock()
	telemetry.NodeSendOf(ctx).Mark("typing_locked", true)
	return n.routes.input.namedSendRefusal(ctx, id, n.SendLocked(ctx, id, text, images, opts))
}

// SendLocked sends to the agent with its input lock held.
func (n Sender) SendLocked(ctx context.Context, id, text string, images []proto.Image, opts inputwire.SendOptions) error {
	if err := n.policy.InputAccess(ctx, id); err != nil {
		return err
	}
	if opts.WaitForEffort {
		if err := n.edits.EffortBarrier(ctx, id); err != nil {
			return err
		}
	}
	if opts.SwitchNow {
		// The assistant's agent_switch (#5973): the switch it picked goes with this message now, or nothing does
		// (switchflow.Flow.ReadyNow). Anything but a running Claude Code agent with that switch waiting is
		// refused here, before a path below could type the message on the launcher the agent runs on.
		if _, err := n.routes.input.switches.ReadyNow(ctx, id); err != nil {
			return err
		}
		opts.ApplySwitch = true
	}
	msg := inputwire.Message{Text: text, Images: images}

	if handled, err := n.alternatives.AppInput(ctx, id, msg, opts.Steer); handled {
		return err
	}
	skills, err := n.media.SelectedInstructions(ctx, id, text)
	if err != nil {
		return err
	}
	if r := n.policy.AgentsListRefusal(id); r != nil { // claudebg.go
		return r
	}
	if _, live := n.routes.input.pane.view.Agent(id); !live {
		// A claude in a pane Persona drives is typed into that pane below, not handed to an outside inbox and not
		// resumed. One outside Persona's panes (the desktop app, another terminal) uses its peer inbox, or a
		// refusal saying why not; never a second claude on the same transcript (claudebg.go).
		if _, driven := n.routes.inventory.DrivenClaudePane(id); !driven {
			if handled, err := n.alternatives.OutsideInput(ctx, id, msg, opts.Steer); handled {
				return err
			}
		}
	}
	n.routes.suggestions.Drop(id)
	if sessionexec.IsExitCommand(text) && len(images) == 0 && !n.policy.AssistantInput(id) {
		return n.stops.Exit(ctx, id)
	}
	pane, err := n.routes.PaneFor(ctx, id)
	if err != nil {
		ctx = n.resume.site.WithResumeHost(ctx, id)
	}
	if re, ok := errors.AsType[*rpc.Error](err); ok && re.Code == sessionexec.CodeRouteUnavailable {
		return err // the leased pane is not this session's: no resume, no new terminal
	}
	if err != nil && n.resume.session.RequiresResume(id) {
		return StoppedRefusal(id) // a stopped Codex or TRAE CLI takes no messages (stopped.go, #4754)
	}

	if err != nil {
		if opts.SwitchNow { // gone since ReadyNow: nothing below would carry the switch out
			return n.routes.input.switches.Dropped(id, sessionexec.Refusal(proto.CodeSwitchUnsupported, fmt.Sprintf("session %s is not running in one of Persona's terminals: there is no agent to switch (%v)", id, err), nil))
		}
		// A transcript a session of the desktop app went on from: the message goes on in that session (#14394).

		if handled, err := n.alternatives.DesktopInput(ctx, id, msg, opts); handled {
			return err
		}
		ctx, err = n.resume.site.ForkTerminal(ctx, id)
		if err != nil {
			return err
		}
		if handled, err := n.alternatives.RuntimeInput(ctx, id, msg, opts); handled {
			return err
		}
		if r := n.resume.notRunningRefusal(ctx, id); r != nil {
			return r
		}
		// A claude outside Persona's panes that has it open (Claude's desktop app, another terminal, a background run)
		// is no stopped agent: refused as open elsewhere, as before (openelsewhere.go).
		if r := n.resume.site.OpenElsewhereRefusal(id); r != nil {
			return r
		}
		// A stopped agent takes no messages; its terminal page's Resume brings it back (stopped.go, #4754). Only a
		// branch nothing has started yet (fork.go) is started by its first message, with the launcher it came from.
		// Desktop-owned sessions return through sendThroughDesktopApp above, including an import or opening failure.
		if !n.resume.session.CanOpen(id) {
			return StoppedRefusal(id)
		}

		return n.resume.session.ResumeInput(ctx, id, msg, opts, skills)
	}
	a, _ := n.routes.input.pane.view.Agent(id)
	return n.drivers.PaneDriver(id, a.Agent, msg, opts, skills).Send(ctx, pane)
}
