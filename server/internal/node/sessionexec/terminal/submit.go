package terminal

import (
	"context"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/switchflow"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/telemetry"
)

type Attachments interface {
	SelectedInstructions(context.Context, string, string) (string, error)
	SaveImages([]proto.Image) ([]string, error)
	AttachSavedImages(string, []string, []proto.Image) string
}

// Plain submits to hosts with no driver-specific confirmation step.
type Plain struct {
	input  Input
	ready  Readiness
	status Steering
	media  Attachments
	id     string
	msg    inputwire.Message
	opts   inputwire.SendOptions
	skills string
}

func NewPlain(input Input, ready Readiness, status Steering, media Attachments, id string, msg inputwire.Message, opts inputwire.SendOptions, skills string) Plain {
	return Plain{input, ready, status, media, id, msg, opts, skills}
}

// send puts the message into the pane of an agent with no steps of its own: the host's prompt takes it or refuses.
func (p Plain) Send(ctx context.Context, pane string) error {
	n := p.input
	if err := n.Enter(ctx, p.id, pane, p.ready, p.status, p.opts); err != nil {
		return err
	}
	text, err := WithSkillsAndImages(p.media, ctx, p.id, p.msg.Text, p.msg, p.skills)
	if err != nil {
		return err
	}
	telemetry.NodeSendOf(ctx).Via("terminal").Mark("preflight_done", true)
	if err := n.PromptFailed(p.id, pane, n.Prompt(ctx, pane, text)); err != nil {
		return err
	}
	n.PromptTyped(ctx, p.id, pane, text, false)
	return nil
}

// escStops: an agent whose turn is not judged here always gets the Esc (#10827).
func (Plain) EscStops(context.Context, string, host.Agent, bool) bool { return true }

// engineSwitchFirst has the user's own message msg to session id's agent in pane, a kind, carry out the switch it waits
// with (switchflow.Flow.First), before a Codex's app-server would take the message. handled says the message went that
// way, or was refused with nothing typed; ps is a switch to another launcher of the same engine, nil when none waits.
func SwitchFirst(flow switchflow.Flow, ctx context.Context, id, pane, kind string, msg inputwire.Message, opts inputwire.SendOptions) (ps *proto.PendingSwitch, handled bool, err error) {
	if !opts.ApplySwitch {
		return nil, false, nil
	}
	if ps, handled, err = flow.First(ctx, id, pane, kind, msg.Text, len(msg.Images) > 0); handled {
		err = telemetry.NodeSendOf(ctx).Via("terminal").Handed(err)
	}
	return ps, handled, err
}

// enterPane checks that pane takes a message for its agent, a kind, and interrupts the running turn first for a message
// that steers.
func (n Input) Enter(ctx context.Context, id, pane string, owner Readiness, status Steering, opts inputwire.SendOptions) error {
	if h, _ := n.pane.hosts.Pane(pane); h != nil && !DrivesScreen(h) {
		opts.Steer = false // botmux queues it as a turn of its own: no Escape to press, no screen to read (#36072)
	}
	if opts.Steer {
		opts.ReadBox = true // never press Escape into an unseen dialog (#5965)
	}
	opts.LockedSession = id
	if err := n.Check(ctx, pane, owner, opts); err != nil {
		if opts.SwitchNow {
			n.switches.Drop(id, err) // a draft or a dialog: nothing typed, and no switch left waiting for the user
		}
		return err
	}
	if opts.Steer {
		return n.Steer(ctx, id, pane, owner, status)
	}
	return nil
}

// withSkillsAndImages is text as it goes into a terminal: behind the instructions of the skills msg names (skills, ""
// for none), before the pictures of msg, saved here, and with no control character a host's paste would act on.
func WithSkillsAndImages(n Attachments, ctx context.Context, id, text string, msg inputwire.Message, skills string) (string, error) {
	if skills != "" {
		// Recheck after pane readiness work; do not carry a selection across a changed environment.
		if _, err := n.SelectedInstructions(ctx, id, msg.Text); err != nil {
			return "", err
		}
		text = skills + "\n\n" + text
	}
	paths, err := n.SaveImages(msg.Images)
	if err != nil {
		return "", err
	}
	if len(paths) > 0 {
		// In a tag so it never mixes with what the user typed; the phone shows these as thumbnails.
		text = n.AttachSavedImages(text, paths, msg.Images)
	}
	return sessionexec.InertControls(text, host.InertEscape), nil // as the host pastes it (HostPrompt): the box and the transcript are matched against it
}
